// SPEC-0008 (TASK-0100): password reset, account setup (with resend) and the
// account activity of the mock panel. The reset and resend routes answer the
// same empty 202 for every address, like the panel (D16, D47).
import { delay, type HttpHandler } from "msw";
import type { Schemas } from "@/lib/api";
import { json, onGet, onPost, problem } from "@/mocks/http";

type ActivityEvent = Schemas["ActivityEvent"];

/** The token of the mock reset link: `/password-reset/confirm#token=<this>`. */
export const MOCK_RESET_TOKEN = "mock-reset-token-0123456789abcdefghijklmnopqrstuv";
/** The token of the mock setup link: `/account-setup#token=<this>`. */
export const MOCK_SETUP_TOKEN = "mock-setup-token-0123456789abcdefghijklmnopqrstuv";
/** An address the mock rate-limits on reset and resend. */
export const MOCK_RATE_LIMITED_EMAIL = "limited@example.com";
/** The panel's response floor for reset and resend (D16), kept by the mock. */
const RESPONSE_FLOOR_MS = 300;

export function makeActivityEvent(overrides: Partial<ActivityEvent> = {}): ActivityEvent {
  return {
    id: 1,
    occurred_at: "2026-11-24T09:15:00Z",
    event: "auth:login",
    actor: { kind: "user", id: "usr_01jd0000000000000000000001", name: "admin" },
    subjects: [{ type: "user", id: "usr_01jd0000000000000000000001", name: "admin" }],
    properties: {},
    ip: "203.0.113.24",
    batch_id: null,
    reported_by_node: false,
    ...overrides,
  };
}

/** The account activity of the mock admin: 60 events, so a second page exists. */
export function mockAccountActivity(): ActivityEvent[] {
  const lobby = { type: "server" as const, id: "srv_01jd0000000000000000000001", name: "Lobby" };
  const named: ActivityEvent[] = [
    makeActivityEvent({
      id: 160,
      occurred_at: "2026-11-24T10:02:00Z",
      event: "server:file.rename",
      subjects: [
        {
          type: "server",
          id: "srv_01jd0000000000000000000002",
          name: "Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen",
        },
      ],
      // Recorded values are user input: they must show as text, never as markup (T-B07).
      properties: {
        file_count: 1,
        paths: [
          "<img src=x onerror=alert(1)>.yml",
          "plugins/Sicherungskopien-der-Hauptwelt-vom-Wochenende-mit-sehr-langem-Namen/config.yml",
        ],
      },
      ip: "2001:db8:85a3:0000:0000:8a2e:0370:7334",
    }),
    makeActivityEvent({
      id: 159,
      occurred_at: "2026-11-24T09:58:00Z",
      event: "server:power.start",
      actor: { kind: "api_key", id: "key_01jd0000000000000000000001", name: "Deploy-Skript" },
      subjects: [lobby],
      ip: "198.51.100.7",
    }),
    makeActivityEvent({
      id: 158,
      occurred_at: "2026-11-24T09:40:00Z",
      event: "server:subuser.update",
      subjects: [lobby, { type: "subuser", id: "sub_01jd0000000000000000000001", name: null }],
      properties: { added_count: 3, removed_count: 1 },
    }),
    makeActivityEvent({
      id: 157,
      occurred_at: "2026-11-24T09:20:00Z",
      event: "account:password.change",
    }),
  ];
  const logins = Array.from({ length: 56 }, (_, index) =>
    makeActivityEvent({
      id: 156 - index,
      occurred_at: new Date(Date.UTC(2026, 10, 23, 23, 0) - index * 3_600_000).toISOString(),
      event: index % 7 === 3 ? "auth:logout" : "auth:login",
    }),
  );
  return [...named, ...logins];
}

export interface AuthFlowsContext {
  scenario: () => string;
  /** SPEC-0009 D15, D48: the captcha of a reset or setup-resend request. */
  verifyCaptcha: (
    purpose: "reset" | "setup",
    solution: Schemas["CaptchaSolution"] | undefined,
  ) => boolean;
  signedIn: () => boolean;
  /** A confirmed reset: the new password, and every session ends (S-03). */
  resetPassword: (password: string) => void;
}

export function createAuthFlowHandlers(context: AuthFlowsContext): HttpHandler[] {
  const linkRequest = async (
    purpose: "reset" | "setup",
    body: { email: string; captcha?: Schemas["CaptchaSolution"] },
  ) => {
    const email = body.email;
    await delay(RESPONSE_FLOOR_MS);
    // Before any outbox write (D48).
    if (!context.verifyCaptcha(purpose, body.captcha)) return problem("captcha_failed");
    if (email.trim().toLowerCase() === MOCK_RATE_LIMITED_EMAIL) {
      return problem("rate_limited", { retryAfterSeconds: 1800 });
    }
    return new Response(null, { status: 202 });
  };
  return [
    onPost("/api/client/auth/password-reset", async ({ request }) =>
      linkRequest("reset", await request.json()),
    ),
    onPost("/api/client/auth/account-setup/resend", async ({ request }) =>
      linkRequest("setup", await request.json()),
    ),
    onPost("/api/client/auth/password-reset/confirm", async ({ request }) => {
      const body = await request.json();
      if (body.token !== MOCK_RESET_TOKEN) return problem("token_invalid");
      if ([...body.password].length < 15) {
        return problem("validation_failed", {
          errors: [{ pointer: "/password", code: "validation_failed" }],
        });
      }
      context.resetPassword(body.password);
      return new Response(null, { status: 204 });
    }),
    onPost("/api/client/auth/account-setup", async ({ request }) => {
      const body = await request.json();
      if (body.token !== MOCK_SETUP_TOKEN) return problem("token_invalid");
      return new Response(null, { status: 204 });
    }),
    onGet("/api/client/account/activity", ({ request }) => {
      if (!context.signedIn()) return problem("unauthorized");
      const scenario = context.scenario();
      if (scenario === "loading") return new Promise<never>(() => {});
      if (scenario === "error") return problem("internal");
      const events = scenario === "empty" ? [] : mockAccountActivity();
      const params = new URL(request.url).searchParams;
      const start = Number(params.get("cursor") ?? "0");
      const limit = Number(params.get("limit") ?? "50");
      const page = events.slice(start, start + limit);
      const next = start + limit < events.length ? String(start + limit) : null;
      return json({ data: page, next_cursor: next });
    }),
  ];
}
