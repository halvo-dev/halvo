// The integrations of the admin settings in the preview (TASK-0598, TASK-0543):
// telemetry with its payload preview, the paste target with the uploads of a
// panel log and a diagnostics bundle, and, before the panel implements them,
// reCAPTCHA, avatars and the three newer sign-in providers. `?integrations=on`
// next to `?mock=…` shows what NOT_SHOWN_YET and IDP_KINDS hide on a real
// panel; the choice stays for the tab. The mail services answer the test mail
// here too, with the texts of the panel (internal/panel/mail/providers.go).
//
// Test steering:
// - `integrations=stale` changes the instance while the dialog of telemetry or
//   of an upload is open: the first confirmation gets 409 preview_stale.
// - A paste address with `fail` in its host takes nothing (502).
import { delay, getResponse, HttpHandler, type WebSocketHandler } from "msw";
import { NOT_SHOWN_YET } from "@/features/admin-settings/settings-groups";
import type { SettingKey } from "@/features/admin-settings/settings-model";
import { IDP_KINDS } from "@/features/identity-providers/idp-form";
import type { Schemas } from "@/lib/api";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";

type TelemetryPreview = Schemas["TelemetryPreview"];

interface IntegrationsState {
  mode: "on" | "stale" | "off";
  telemetry: boolean;
  lastSentAt: string | null;
  servers: number;
  /** Lines the texts of the uploads have gained since the preview was opened. */
  grown: number;
}

const STORAGE_KEY = "halvo.mock-integrations";
const SWITCH_KEY = "integrations.telemetry.enabled";
const URL_KEYS: readonly SettingKey[] = ["integrations.paste.url", "integrations.telemetry.url"];

function load(): IntegrationsState {
  const params = new URLSearchParams(window.location.search);
  const asked = params.get("integrations");
  const initial: IntegrationsState = {
    mode: asked === "on" || asked === "stale" ? asked : "off",
    telemetry: false,
    lastSentAt: null,
    servers: 18,
    grown: 0,
  };
  if (asked !== null || params.get("mock") !== null) return initial;
  try {
    const stored = window.sessionStorage.getItem(STORAGE_KEY);
    if (stored !== null) return JSON.parse(stored) as IntegrationsState;
  } catch {
    // Fall through to the default.
  }
  return initial;
}

function payloadOf(state: IntegrationsState): TelemetryPreview["payload"] {
  const node = {
    arch: "amd64",
    cgroup_version: 2,
    contract_version: "1.8",
    cpu_count: 16,
    daemon_version: "1.0.0-beta.1",
    docker_version: "29.1.3",
    kernel_major_minor: "6.8",
    memory_gib_bucket: 64,
    os_family: "debian",
    runc_version: "1.4.0",
    storage_driver: "overlay2",
  };
  return {
    counts: {
      allocations: 120,
      allocations_used: 31,
      backup_bytes_bucket: 256,
      backups: 74,
      database_hosts: 1,
      eggs: 23,
      mounts: 2,
      nodes: 2,
      root_admins: 1,
      servers: state.servers,
      servers_suspended: 1,
      users: 9,
    },
    features: {
      avatar_provider: "initials",
      captcha: "pow",
      idp_kinds: ["discord", "oidc"],
      macvlan_nodes: 0,
      mfa_required: "admins",
    },
    instance_id: "",
    nodes: [node, { ...node, cpu_count: 8, memory_gib_bucket: 32 }],
    panel: {
      arch: "amd64",
      os_family: "debian",
      postgres_major: 18,
      version: "1.0.0-beta.1",
    },
    schema: "halvo-telemetry-v1",
    sent_at: "",
  };
}

export interface IntegrationsMockContext {
  signedIn: () => boolean;
  rootAdmin: () => boolean;
  canRead: () => boolean;
  sudoActive: () => boolean;
  /** The settings handlers behind these ones, and the value a key has there. */
  settings: { handlers: HttpHandler[]; value: (key: SettingKey) => string | number | boolean };
  /** Every handler of the panel: the uploads read their text as the pages do. */
  panel: () => readonly (HttpHandler | WebSocketHandler)[];
}

/** Lines per page of the log, and the most an upload sends (D57). */
const PAGE_LINES = 1000;

async function sha256Of(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(digest)].map((byte) => byte.toString(16).padStart(2, "0")).join("");
}

/** Before the settings handlers: what these do not answer falls through to them. */
export function createIntegrationsHandlers(ctx: IntegrationsMockContext): HttpHandler[] {
  const state = load();
  const save = () => {
    try {
      window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(state));
    } catch {
      // Mock state is best effort.
    }
  };
  save();
  if (state.mode !== "off") {
    NOT_SHOWN_YET.length = 0;
    for (const kind of ["facebook", "x", "bitbucket"] as const) {
      if (!IDP_KINDS.includes(kind)) IDP_KINDS.push(kind);
    }
  }

  /** The SHA-256 stands for the payload; any text of its form does. */
  const sha256 = () => state.servers.toString(16).padStart(64, "0");
  const text = (key: SettingKey) => String(ctx.settings.value(key)).trim();
  const refuseChange = () => {
    if (!ctx.signedIn()) return problem("unauthorized");
    if (!ctx.rootAdmin()) return problem("root_session_required");
    return ctx.sudoActive() ? undefined : problem("sudo_required");
  };

  const read = (request: Request, path: string) =>
    getResponse(
      ctx.panel().filter((handler) => handler instanceof HttpHandler),
      new Request(new URL(path, request.url)),
    );
  const grown = () => `{"level":"INFO","msg":"a new line"}\n`.repeat(state.grown);

  /** The last lines of the day as the upload sends them, or the refusal of the log. */
  async function logText(request: Request, date: string): Promise<string | Response> {
    const level = new URL(request.url).searchParams.get("level") ?? "debug";
    const lines: string[] = [];
    let cursor: string | null = "0";
    while (cursor !== null) {
      const page = await read(
        request,
        `/api/application/logs/${date}?level=${level}&limit=${PAGE_LINES}&cursor=${cursor}`,
      );
      if (page?.ok !== true) return page ?? problem("logs_not_found");
      const body = (await page.json()) as Schemas["PanelLogPage"];
      lines.push(...body.lines);
      cursor = body.next_cursor;
    }
    const kept = lines.slice(-PAGE_LINES);
    return (kept.length === 0 ? "" : `${kept.join("\n")}\n`) + grown();
  }

  async function bundleText(request: Request, nodeId: string): Promise<string | Response> {
    const answer = await read(request, `/api/application/nodes/${nodeId}/diagnostics/download`);
    if (answer?.ok !== true) return answer ?? problem("not_found");
    return (await answer.text()) + grown();
  }

  async function previewed(content: string | Response) {
    if (content instanceof Response) return content;
    return json({
      content,
      lines: content.split("\n").length - 1,
      bytes: new TextEncoder().encode(content).length,
      sha256: await sha256Of(content),
    });
  }

  async function uploaded(content: () => Promise<string | Response>, seen: string) {
    if (state.mode === "stale") {
      state.mode = "on";
      state.grown += 1;
      save();
    }
    const now = await content();
    if (now instanceof Response) return now;
    if (!ctx.sudoActive()) return problem("sudo_required");
    if (ctx.settings.value("integrations.paste.enabled") !== true) {
      return problem("integration_disabled");
    }
    if (seen !== (await sha256Of(now))) return problem("preview_stale");
    await delay(200);
    const target = new URL(text("integrations.paste.url"));
    return target.hostname.includes("fail")
      ? problem("integration_failed", { detail: "The target answered with status 500." })
      : json({ url: `${target.origin}/${seen.slice(0, 12)}` });
  }

  return [
    onGet("/api/application/logs/{date}/upload-preview", async ({ params, request }) =>
      previewed(await logText(request, params.date)),
    ),
    onPost("/api/application/logs/{date}/upload", async ({ params, request }) =>
      uploaded(() => logText(request, params.date), (await request.clone().json()).content_sha256),
    ),
    onGet(
      "/api/application/nodes/{node_id}/diagnostics/upload-preview",
      async ({ params, request }) => previewed(await bundleText(request, params.node_id)),
    ),
    onPost("/api/application/nodes/{node_id}/diagnostics/upload", async ({ params, request }) =>
      uploaded(
        () => bundleText(request, params.node_id),
        (await request.clone().json()).content_sha256,
      ),
    ),
    // The telemetry switch is no stored setting here; the rest of the list is the settings mock's.
    onGet("/api/application/settings", async ({ request }) => {
      if (!state.telemetry) return undefined;
      const answer = await getResponse(ctx.settings.handlers, request);
      if (answer?.ok !== true) return undefined;
      const list = (await answer.json()) as Schemas["SettingsList"];
      return json({
        data: list.data.map((setting) =>
          setting.key === SWITCH_KEY
            ? ({ ...setting, value: true, source: "database" } as Schemas["Setting"])
            : setting,
        ),
      });
    }),
    onPatch("/api/application/settings", async ({ request }) => {
      // A copy: the settings mock behind this one reads the body too.
      const { values } = await request.clone().json();
      const changed = values as Partial<Record<SettingKey, string | number | boolean | null>>;
      if (changed[SWITCH_KEY] !== undefined) {
        return problem("validation_failed", {
          errors: [{ pointer: `/values/${SWITCH_KEY}`, code: "validation_failed" }],
        });
      }
      const wrong = URL_KEYS.filter((key) => {
        const url = changed[key];
        return typeof url === "string" && url !== "" && !url.startsWith("https://");
      });
      if (wrong.length > 0) {
        return problem("setting_invalid", {
          errors: wrong.map((key) => ({ pointer: `/values/${key}`, code: "setting_invalid" })),
        });
      }
      const url = changed["integrations.paste.url"];
      if (
        changed["integrations.paste.enabled"] === true &&
        (url === undefined ? text("integrations.paste.url") : (url ?? "")) === ""
      ) {
        return problem("integration_not_configured", {
          errors: [
            { pointer: "/values/integrations.paste.url", code: "integration_not_configured" },
          ],
        });
      }
      return undefined;
    }),
    onGet("/api/application/telemetry/preview", () => {
      if (!ctx.signedIn()) return problem("unauthorized");
      if (!ctx.canRead()) return problem("forbidden");
      const preview: TelemetryPreview = {
        payload: payloadOf(state),
        sha256: sha256(),
        last_sent_at: state.lastSentAt,
        last_status: state.lastSentAt === null ? null : "succeeded",
      };
      return json(preview);
    }),
    onPost("/api/application/telemetry/enable", async ({ request }) => {
      const refused = refuseChange();
      if (refused !== undefined) return refused;
      const { preview_sha256: seen } = await request.json();
      if (text("integrations.telemetry.url") === "") return problem("integration_not_configured");
      if (state.mode === "stale") {
        state.mode = "on";
        state.servers += 1;
        save();
      }
      if (seen !== sha256()) return problem("preview_stale");
      state.telemetry = true;
      save();
      return new Response(null, { status: 204 });
    }),
    onPost("/api/application/telemetry/disable", () => {
      const refused = refuseChange();
      if (refused !== undefined) return refused;
      state.telemetry = false;
      save();
      return new Response(null, { status: 204 });
    }),
    // A mail service instead of SMTP: the settings mock knows SMTP only.
    onPost("/api/application/settings/mail/test", async ({ request }) => {
      const transport = text("mail.transport");
      if (transport === "smtp" || !ctx.signedIn()) return undefined;
      const { to } = await request.json();
      await delay(200);
      if (transport === "log") {
        return json({
          ok: true,
          error_type: null,
          detail: "The test mail delivery metadata was logged.",
        });
      }
      if (transport === "sendmail") {
        return json({
          ok: false,
          error_type: "urn:halvo:problem:mail_send_failed",
          detail: "The sendmail executable could not be run.",
        });
      }
      return to.startsWith("fail@")
        ? json({
            ok: false,
            error_type: "urn:halvo:problem:mail_send_failed",
            detail: "The mail provider returned HTTP 401.",
          })
        : json({
            ok: true,
            error_type: null,
            detail: "The test mail was accepted by the configured transport.",
          });
    }),
  ];
}
