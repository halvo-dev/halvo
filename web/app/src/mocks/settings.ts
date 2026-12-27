// The SPEC-0008 settings part of the MSW-backed preview (TASK-0101): the
// instance settings store (D20) with environment locks, the write-only SMTP
// password (only whether one is stored is kept, never the value, also not in
// the mock's session storage), the test mail (D19) and the per-user server
// notification settings (D14). Typed from the generated client like panel.ts.
//
// The `servers` scenario has mail set up, a stored password and two keys
// locked by the environment; every other scenario starts unconfigured.
// Test mail recipients steer the answer: `fail@…` is rejected by the mail
// server, `slow@…` waits a few seconds.
import { type SettingKey, settingsCatalog } from "@halvo/api-client";
import type { Permission } from "@halvo/permissions";
import { delay, type HttpHandler } from "msw";
import type { Schemas } from "@/lib/api";
import { type CoreOpsContext, reachable } from "@/mocks/core-ops";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";

type Setting = Schemas["Setting"];
type Value = string | number | boolean;

interface SettingsMockState {
  /** Database overrides (D20 source `database`); never the secret. */
  values: Partial<Record<SettingKey, Value>>;
  /** Environment values (D11: they lock the key). */
  environment: Partial<Record<SettingKey, Value>>;
  /** Whether an SMTP password is stored in the database (never its value). */
  passwordStored: boolean;
  /** Whether the environment sets the SMTP password. */
  passwordFromEnvironment: boolean;
  /** Test mails sent per admin (D19: five per hour). */
  testMails: number;
  /** Per server and user (D14). */
  notifications: Record<string, Schemas["NotificationSettings"]>;
}

const STORAGE_KEY = "halvo.mock-settings";
const SECRET_KEY = "mail.password";
/** Every write-only key of the catalog; only whether a value is stored is kept. */
const SECRET_KEYS: ReadonlySet<SettingKey> = new Set(
  settingsCatalog.filter((entry) => entry.secret).map((entry) => entry.key),
);
const TEST_MAIL_LIMIT = 5;

/** SPEC-0009 (TASK-0154): the signed-out captcha scenarios start with the captcha on. */
const CAPTCHA_SCENARIOS: Partial<Record<string, Partial<Record<SettingKey, Value>>>> = {
  "captcha-pow": { "auth.captcha": "pow" },
  "captcha-limited": { "auth.captcha": "pow" },
  "captcha-turnstile": {
    "auth.captcha": "turnstile",
    "auth.turnstile.site_key": "mock-turnstile-site-key",
    "auth.turnstile.secret_key": true,
  },
  "captcha-recaptcha": {
    "auth.captcha": "recaptcha",
    "auth.recaptcha.site_key": "mock-recaptcha-site-key",
    "auth.recaptcha.secret_key": true,
  },
};

function initialSettings(
  configured: boolean,
  captcha: Partial<Record<SettingKey, Value>> = {},
): SettingsMockState {
  return {
    values: configured
      ? {
          "mail.host": "smtp.example.com",
          "mail.username": "halvo@example.com",
          "mail.from_name": "Benachrichtigungsdienst-des-Weltenbummler-Minecraft-Netzwerks",
          "mail.notify.subuser_removed": false,
          "webhooks.retention_days": 14,
        }
      : { ...captcha },
    environment: configured
      ? { "mail.from_address": "noreply@example.com", "activity.retention_days": 180 }
      : {},
    passwordStored: configured,
    passwordFromEnvironment: false,
    testMails: 0,
    notifications: {},
  };
}

function load(): SettingsMockState {
  const scenario = new URLSearchParams(window.location.search).get("mock");
  if (scenario !== null) {
    const initial = initialSettings(
      scenario === "servers" ||
        scenario === "settings-admin" ||
        scenario === "parity" ||
        scenario === "parity-remote",
      CAPTCHA_SCENARIOS[scenario] ?? {},
    );
    // SPEC-0014 D40 (TASK-0137): the instance shows decimal sizes; the account follows it.
    if (scenario === "parity" || scenario === "parity-remote") {
      initial.values["app.units"] = "decimal";
    }
    return initial;
  }
  try {
    const stored = window.sessionStorage.getItem(STORAGE_KEY);
    if (stored !== null) return JSON.parse(stored) as SettingsMockState;
  } catch {
    // Fall through to the default.
  }
  return initialSettings(false);
}

/** The settings handlers plus the effective value of a key (environment, database, default). */
export function createSettingsMock(
  ctx: CoreOpsContext,
  /** SPEC-0009 D49: root-only keys need sudo mode (the mock sudo window of auth-account.ts). */
  sudoActive: () => boolean = () => true,
  /** SPEC-0010: the session's admin grants (root: all; a mock role holder: its set). */
  can: (permission: Permission) => boolean = () => ctx.user().root_admin,
): {
  handlers: HttpHandler[];
  value: (key: SettingKey) => Value;
} {
  const state = load();
  const save = () => {
    try {
      window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(state));
    } catch {
      // Mock state is best effort.
    }
  };
  save();

  function list(): Schemas["SettingsList"] {
    const data: Setting[] = settingsCatalog.map((entry): Setting => {
      if (entry.secret) {
        const locked =
          entry.key === SECRET_KEY
            ? state.passwordFromEnvironment
            : state.environment[entry.key] !== undefined;
        const stored =
          entry.key === SECRET_KEY ? state.passwordStored : state.values[entry.key] !== undefined;
        return {
          key: entry.key,
          type: "string",
          value: null,
          has_value: locked || stored,
          source: locked ? "environment" : stored ? "database" : "default",
          locked,
          ...("root_only" in entry ? { root_only: entry.root_only } : {}),
        };
      }
      const fromEnvironment = state.environment[entry.key];
      const stored = state.values[entry.key];
      const value = fromEnvironment ?? stored ?? entry.default;
      return {
        key: entry.key,
        type: entry.type,
        value,
        has_value: value !== "",
        source:
          fromEnvironment !== undefined
            ? "environment"
            : stored !== undefined
              ? "database"
              : "default",
        locked: fromEnvironment !== undefined,
        ...("root_only" in entry ? { root_only: entry.root_only } : {}),
      };
    });
    return { data };
  }

  /** The catalog check of one value (the panel's `setting_invalid`). */
  function valid(key: SettingKey, value: unknown): boolean {
    const entry = settingsCatalog.find((candidate) => candidate.key === key);
    if (entry === undefined) return false;
    switch (entry.type) {
      case "bool":
        return typeof value === "boolean";
      case "int":
        return (
          typeof value === "number" &&
          Number.isInteger(value) &&
          (!("min" in entry) || value >= entry.min) &&
          (!("max" in entry) || value <= entry.max)
        );
      case "enum":
        return (
          typeof value === "string" && "values" in entry && entry.values.some((v) => v === value)
        );
      case "string":
        return (
          typeof value === "string" &&
          !value.includes("\u0000") &&
          (!("max_len" in entry) || [...value].length <= entry.max_len)
        );
    }
  }

  const value = (key: SettingKey): Value => {
    const entry = settingsCatalog.find((candidate) => candidate.key === key);
    return state.environment[key] ?? state.values[key] ?? entry?.default ?? "";
  };

  const handlers: HttpHandler[] = [
    onGet("/api/application/settings", () => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!can("admin.settings.read")) return problem("forbidden");
      return json(list());
    }),
    onPatch("/api/application/settings", async ({ request }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!can("admin.settings.manage")) return problem("forbidden");
      const body = await request.json();
      const entries = Object.entries(body.values) as [SettingKey, Value | null | undefined][];
      const errors = entries
        .filter(([key, value]) => value !== null && value !== undefined && !valid(key, value))
        .map(([key]) => ({ pointer: `/values/${key}`, code: "setting_invalid" }));
      if (errors.length > 0) return problem("setting_invalid", { errors });
      const rootOnly = entries.some(([key]) =>
        settingsCatalog.some((entry) => entry.key === key && "root_only" in entry),
      );
      // SPEC-0009 D49, D84: root-only keys need a human root admin in sudo mode.
      if (rootOnly && !ctx.user().root_admin) return problem("root_session_required");
      if (rootOnly && !sudoActive()) return problem("sudo_required");
      for (const [key] of entries) {
        if (
          key === SECRET_KEY ? state.passwordFromEnvironment : state.environment[key] !== undefined
        )
          return problem("setting_locked");
      }
      for (const [key, value] of entries) {
        if (value === undefined) continue;
        if (key === SECRET_KEY) {
          // Only the fact that a password is stored; the value is dropped here.
          state.passwordStored = value !== null && value !== "";
        } else if (SECRET_KEYS.has(key)) {
          // The same for every other secret: a marker, never the value.
          if (value === null || value === "") delete state.values[key];
          else state.values[key] = true;
        } else if (value === null) {
          delete state.values[key];
        } else {
          state.values[key] = value;
        }
      }
      save();
      return json(list());
    }),
    onPost("/api/application/settings/mail/test", async ({ request }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!can("admin.settings.manage")) return problem("forbidden");
      const { to } = await request.json();
      const host = state.environment["mail.host"] ?? state.values["mail.host"] ?? "";
      if (host === "") return problem("mail_not_configured");
      if (state.testMails >= TEST_MAIL_LIMIT) {
        return problem("rate_limited", { retryAfterSeconds: 3_000 });
      }
      state.testMails += 1;
      save();
      await delay(to.startsWith("slow@") ? 4_000 : 400);
      if (to.startsWith("fail@")) {
        return json({
          ok: false,
          error_type: "urn:halvo:problem:mail_send_failed",
          detail: `550 5.1.1 <${to}>: Recipient address rejected: User unknown in virtual mailbox table`,
        });
      }
      return json({ ok: true, error_type: null, detail: "250 2.0.0 Ok: queued as 4XyZ1" });
    }),
    onGet("/api/client/servers/{server_id}/notification-settings", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const server = reachable(ctx, params.server_id);
      if (server === undefined) return problem("not_found");
      return json(
        state.notifications[`${server.id}:${ctx.user().id}`] ?? {
          backup_finished_manual: false,
          backup_finished_scheduled: false,
        },
      );
    }),
    onPatch(
      "/api/client/servers/{server_id}/notification-settings",
      async ({ params, request }) => {
        if (!ctx.signedIn()) return problem("unauthorized");
        const server = reachable(ctx, params.server_id);
        if (server === undefined) return problem("not_found");
        if (server.suspended === true && !ctx.user().root_admin) return problem("server_suspended");
        const body = await request.json();
        const saved = {
          backup_finished_manual: body.backup_finished_manual,
          backup_finished_scheduled: body.backup_finished_scheduled,
        };
        state.notifications[`${server.id}:${ctx.user().id}`] = saved;
        save();
        return json(saved);
      },
    ),
  ];
  return { handlers, value };
}
