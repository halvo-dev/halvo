// MOCK BUILDS ONLY: the SPEC-0012 operations of the mock panel (TASK-0118):
// update overview, checks and runs that advance one step per poll (the panel
// run turns maintenance on and off), node updates, the egg index, the mail
// delivery status, the setup wizard with its code, steps and handover, and
// the 503 `maintenance` gate of the `maintenance` scenario.
import { type HttpHandler, http } from "msw";
import type {
  EggImportPreview,
  EggIndexSource,
  IndexEgg,
  MailDeliveryStatus,
  NodeUpdateState,
  SetupState,
  SetupStep,
  SetupStepState,
  UpdateOverview,
  UpdateRun,
  UpdateStep,
} from "@/lib/api";
import type { Locale } from "@/lib/i18n";
import { json, onDelete, onGet, onPost, onPut, problem } from "@/mocks/http";
import {
  CHANGELOG,
  EGG_INDEX_SOURCE_ID,
  makeEggIndexSource,
  makeIndexEgg,
  makeMailDeliveryStatus,
  makeNodeUpdateState,
  makeRelease,
  makeUpdateOverview,
  makeUpdateRun,
  SETUP_STEPS,
  THIRD_PARTY_SOURCE_ID,
} from "@/mocks/update-fixtures";

/** The setup code `sudo halvo setup code` "printed" in the mock (a fixture, not a secret). */
export const MOCK_SETUP_CODE = "ABCD-EFGH-2345";
/** The one-time handover token of the mock's instance step with a domain (a fixture). */
export const MOCK_HANDOVER_TOKEN = "mock-handover-token-0123456789abcdef";

const REQUIRED: ReadonlySet<SetupStep> = new Set(["language", "instance", "admin"]);
const PANEL_STEPS: readonly UpdateStep[] = [
  "preflight",
  "maintenance_on",
  "dump",
  "cache",
  "install",
  "migrate",
  "restart",
  "health",
  "maintenance_off",
];
const NODE_STEPS: readonly UpdateStep[] = [
  "fetch",
  "verify",
  "stage",
  "install",
  "restart",
  "check",
];

export interface SetupMockState {
  initialized: boolean;
  completed: boolean;
  session: boolean;
  steps: SetupStepState[];
  /** The pending handover token (single use), or null. */
  handover: string | null;
  codeFailures: number;
  /** The terminal commands of D33 "ran" after the first confirmation attempt. */
  recoveryTried: boolean;
  masterKeyTried: boolean;
}

export interface UpdateSetupMockState {
  overview: UpdateOverview;
  sources: EggIndexSource[];
  eggs: IndexEgg[];
  mailFailing: boolean;
  setup: SetupMockState;
  /**
   * The `maintenance` scenario: the first gated request starts a maintenance
   * of this many ms (null: none), answered 503 with Retry-After 5 s.
   */
  maintenanceMs: number | null;
  /** When the running maintenance ends (ms since the epoch), or null. */
  maintenanceUntil: number | null;
  /**
   * Nodes whose daemon runs with HALVOD_SELF_UPDATE=disabled (TASK-0317): it
   * refuses every node run with feature_unavailable (TASK-0327).
   */
  selfUpdateOff?: string[];
}

export type UpdateSetupSeed =
  | "plain"
  | "updates"
  | "updates-blocked"
  | "updates-held"
  | "updates-node-off"
  | "maintenance"
  | "setup"
  | "setup-uninitialized"
  | "setup-completed";

function initialSetup(seed: UpdateSetupSeed): SetupMockState {
  return {
    initialized: seed !== "setup-uninitialized",
    completed: seed === "setup-completed" || !seed.startsWith("setup"),
    session: false,
    steps: SETUP_STEPS.map((step) => ({ step, state: "pending", required: REQUIRED.has(step) })),
    // The `setup` seed also accepts the handover link once (`/setup#token=…`).
    handover: seed === "setup" ? MOCK_HANDOVER_TOKEN : null,
    codeFailures: 0,
    recoveryTried: false,
    masterKeyTried: false,
  };
}

function seededNodes(): NodeUpdateState[] {
  return [
    makeNodeUpdateState(),
    makeNodeUpdateState({
      node_id: "node_01jd0000000000000000000002",
      name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02",
      version: "0.9.4",
      contract_version: "v1.7",
      compatibility: "outdated",
      online: false,
      run: null,
    }),
    makeNodeUpdateState({
      node_id: "node_01jd0000000000000000000003",
      name: "node-3",
      version: "1.0.0",
      contract_version: "v1.8",
      compatibility: "previous",
      run: makeUpdateRun({
        id: "upd_01jd0000000000000000000003",
        target: "node",
        node_id: "node_01jd0000000000000000000003",
        from_version: "1.0.0",
        to_version: "1.0.1",
        state: "rolled_back",
        step: "rollback",
        failed_step: "check",
        error_code: "update_state_failed",
        detail: "halvod doctor --quick: docker socket not reachable\nreinstalled halvod 1.0.0",
        created_at: "2026-11-22T10:00:00Z",
        updated_at: "2026-11-22T10:06:00Z",
        finished_at: "2026-11-22T10:06:00Z",
      }),
    }),
  ];
}

function initialOverview(seed: UpdateSetupSeed): UpdateOverview {
  if (seed === "updates-blocked") {
    return makeUpdateOverview({
      deployment: "compose",
      self_update: "disabled_compose",
      index: {
        state: "invalid",
        checked_at: "2026-11-25T06:00:00Z",
        issued_at: "2026-11-01T00:00:00Z",
        expires_at: "2026-11-20T00:00:00Z",
        error_code: "update_index_rollback",
      },
      available: makeRelease({ version: "1.2.0-beta.1", channel: "beta" }),
      channel: "beta",
      preflight: {
        ok: false,
        checked_at: "2026-11-25T06:00:00Z",
        checks: [
          { check: "artifact", status: "ok", detail: "" },
          {
            check: "disk_space",
            status: "failed",
            detail: "Needs 3.2 GiB free on /var/lib/halvo-update, 1.1 GiB are free.",
          },
          {
            check: "release_source",
            status: "failed",
            detail:
              "update.base_url is https://releases.example.com, the update configuration names https://mirror.example.org.",
          },
          { check: "self_update", status: "failed", detail: "Compose deployment." },
        ],
      },
      maintenance: true,
      runs: [
        makeUpdateRun({
          id: "upd_01jd0000000000000000000004",
          state: "rollback_failed",
          step: "rollback",
          failed_step: "migrate",
          error_code: "internal",
          detail: "pg_restore: error: could not connect to the database\n(redacted)",
          finished_at: "2026-11-24T08:10:00Z",
        }),
      ],
      nodes: seededNodes(),
    });
  }
  if (seed === "updates-held") {
    // TASK-0317/TASK-0329: the watch failed after a schema change; the run is
    // held at check (never at rollback) with maintenance mode on again.
    return makeUpdateOverview({
      maintenance: true,
      runs: [
        makeUpdateRun({
          id: "upd_01jd0000000000000000000005",
          from_version: "1.0.0",
          to_version: "1.1.0",
          state: "rollback_failed",
          step: "check",
          failed_step: "check",
          error_code: "internal",
          detail:
            "GET /health answered 503 three times in a row\nnot rolled back: this update changed the database schema, so a rollback would restore the pre-update dump and drop every change made since maintenance mode went off; 1.1.0 stays installed",
          created_at: "2026-11-30T08:00:00Z",
          updated_at: "2026-11-30T08:05:00Z",
          finished_at: "2026-11-30T08:05:00Z",
        }),
      ],
      nodes: seededNodes(),
    });
  }
  if (seed === "updates" || seed === "updates-node-off") {
    const nodes = seededNodes();
    const runs: UpdateRun[] = [];
    const first = nodes[0];
    if (seed === "updates-node-off" && first !== undefined) {
      const refused = makeUpdateRun({
        id: "upd_01jd0000000000000000000005",
        target: "node",
        node_id: first.node_id,
        from_version: first.version,
        to_version: "1.1.0",
        state: "failed",
        step: "fetch",
        failed_step: "fetch",
        error_code: "feature_unavailable",
        detail: SELF_UPDATE_OFF_DETAIL,
        created_at: "2026-11-25T09:00:00Z",
        updated_at: "2026-11-25T09:00:01Z",
        finished_at: "2026-11-25T09:00:01Z",
      });
      first.run = refused;
      runs.push(refused);
    }
    return makeUpdateOverview({
      available: makeRelease(),
      preflight: {
        ok: true,
        checked_at: "2026-11-25T06:00:00Z",
        checks: [
          { check: "artifact", status: "ok", detail: "halvo_1.1.0_amd64.deb" },
          { check: "min_upgrade_from", status: "ok", detail: "" },
          { check: "disk_space", status: "ok", detail: "" },
          { check: "pg_dump_version", status: "ok", detail: "" },
          { check: "no_other_run", status: "ok", detail: "" },
          { check: "release_keys", status: "ok", detail: "" },
          { check: "self_update", status: "ok", detail: "" },
          { check: "release_source", status: "ok", detail: "" },
        ],
      },
      runs: [
        ...runs,
        makeUpdateRun({
          id: "upd_01jd0000000000000000000002",
          from_version: "0.9.0",
          to_version: "1.0.0",
          state: "rolled_back",
          step: "rollback",
          failed_step: "health",
          error_code: "update_state_failed",
          detail:
            "GET /health answered 503 after 120 s\nrestored halvo 0.9.0 from /var/lib/halvo-update/cache",
          created_at: "2026-11-18T08:00:00Z",
          updated_at: "2026-11-18T08:07:00Z",
          finished_at: "2026-11-18T08:07:00Z",
        }),
        makeUpdateRun({
          id: "upd_01jd0000000000000000000001",
          from_version: "0.9.0",
          to_version: "1.0.0",
          created_at: "2026-11-19T08:00:00Z",
          updated_at: "2026-11-19T08:04:00Z",
          finished_at: "2026-11-19T08:04:00Z",
        }),
      ],
      nodes,
    });
  }
  return makeUpdateOverview();
}

export function initialUpdateSetup(seed: UpdateSetupSeed): UpdateSetupMockState {
  return {
    overview: initialOverview(seed),
    sources: [
      makeEggIndexSource(),
      makeEggIndexSource({
        id: THIRD_PARTY_SOURCE_ID,
        name: "Community-Eggs-Sammlung-mit-sehr-langem-Namen",
        url: "https://eggs.example.org/community/index.json",
        default: false,
        state: {
          state: "unsigned",
          fetched_at: "2026-11-25T07:00:00Z",
          issued_at: "2026-11-25T00:00:00Z",
          expires_at: "2026-12-25T00:00:00Z",
          egg_count: 1,
          error_code: null,
        },
        created_at: "2026-11-10T00:00:00Z",
      }),
    ],
    eggs: [
      makeIndexEgg(),
      makeIndexEgg({
        id: "velocity",
        name: "Velocity",
        description: "Proxy für Minecraft-Netzwerke.\nVerbindet Paper-Server zu einem Netzwerk.",
        tags: ["minecraft", "proxy"],
      }),
      makeIndexEgg({
        id: "forge-modpack",
        source_id: THIRD_PARTY_SOURCE_ID,
        name: "Forge-Modpack-Server-mit-außergewöhnlich-langem-Namen",
        description: "Unsigned community egg. <script>alert(1)</script> stays text.",
        tags: ["forge"],
        format: "PTDL_v2",
        signed: false,
      }),
    ],
    mailFailing: seed === "updates-blocked",
    setup: initialSetup(seed),
    maintenanceMs: seed === "maintenance" ? 4_000 : null,
    maintenanceUntil: null,
    selfUpdateOff: seed === "updates-node-off" ? ["node_01jd0000000000000000000001"] : [],
  };
}

/** The setup answer of the session (D19: without one only `initialized`). */
function setupState(setup: SetupMockState, handoverUrl: string | null = null): SetupState {
  if (!setup.session) {
    return {
      initialized: setup.initialized,
      session: false,
      steps: [],
      current_step: null,
      session_expires_at: null,
      handover_url: handoverUrl,
    };
  }
  const current = setup.steps.find((step) => step.state === "pending")?.step ?? null;
  return {
    initialized: true,
    session: true,
    steps: setup.steps.map((step) => ({ ...step })),
    current_step: current,
    session_expires_at: new Date(Date.now() + 2 * 3_600_000).toISOString(),
    handover_url: handoverUrl,
  };
}

const now = () => new Date().toISOString();

/** The daemon's refusal with HALVOD_SELF_UPDATE=disabled (internal/daemon/selfupdate). */
const SELF_UPDATE_OFF_DETAIL =
  "self-update is disabled on this node (HALVOD_SELF_UPDATE=disabled); update its packages by hand";

/**
 * One step further per poll; the panel run switches maintenance on and off
 * (D11, D13). A node with self-update off refuses its run at once (TASK-0327).
 */
function advance(run: UpdateRun, overview: UpdateOverview, selfUpdateOff: string[] = []): void {
  if (run.state !== "requested" && run.state !== "running") return;
  const order = run.target === "panel" ? PANEL_STEPS : NODE_STEPS;
  run.updated_at = now();
  if (run.target === "node" && run.node_id !== null && selfUpdateOff.includes(run.node_id)) {
    run.state = "failed";
    run.step = "fetch";
    run.failed_step = "fetch";
    run.error_code = "feature_unavailable";
    run.detail = SELF_UPDATE_OFF_DETAIL;
    run.finished_at = now();
    return;
  }
  if (run.state === "requested") {
    run.state = "running";
    run.step = order[0] ?? null;
    return;
  }
  const index = run.step === null ? -1 : order.indexOf(run.step);
  const next = order[index + 1];
  if (next === undefined) {
    run.state = "succeeded";
    run.finished_at = now();
    if (run.target === "panel") {
      overview.maintenance = false;
      overview.current = { ...overview.current, version: run.to_version };
      overview.available = null;
      overview.preflight = null;
    } else {
      const node = overview.nodes.find((candidate) => candidate.node_id === run.node_id);
      if (node !== undefined) node.version = run.to_version;
    }
    return;
  }
  run.step = next;
  if (run.target === "panel" && next === "maintenance_on") overview.maintenance = true;
  if (run.target === "panel" && next === "maintenance_off") overview.maintenance = false;
}

export interface UpdateSetupContext {
  state: () => UpdateSetupMockState;
  signedIn: () => boolean;
  /** The session may read (or manage) updates: a root admin in the mock. */
  admin: () => boolean;
  sudoActive: () => boolean;
  nextId: (prefix: string) => string;
  save: () => void;
  /** Stores the SPEC-0002 preview of a fetched index egg (the mock's egg import store). */
  importPreview: (eggUrl: string) => EggImportPreview;
  /** The admin step creates the root admin, who then signs in normally (D45(8)). */
  createAdmin: (username: string, email: string, password: string) => void;
  setLocale: (locale: Locale) => void;
}

/** Requests that stay up in maintenance (D49(1)): sign-in, the state probe, health and branding. */
function maintenanceExempt(pathname: string): boolean {
  return (
    pathname.startsWith("/api/client/auth/") ||
    pathname.startsWith("/api/setup/") ||
    pathname.startsWith("/health") ||
    pathname.startsWith("/branding/")
  );
}

export function createUpdateSetupHandlers(context: UpdateSetupContext): HttpHandler[] {
  const { save } = context;
  const overview = () => context.state().overview;
  const setup = () => context.state().setup;
  const guard = () =>
    !context.signedIn()
      ? problem("unauthorized")
      : !context.admin()
        ? problem("forbidden")
        : undefined;

  return [
    // The `maintenance` scenario: the first requests of a non-admin are answered 503 (D13).
    http.all("/api/*", ({ request }) => {
      const state = context.state();
      if (state.maintenanceMs === null) return undefined;
      if (maintenanceExempt(new URL(request.url).pathname)) return undefined;
      if (state.maintenanceUntil === null) {
        state.maintenanceUntil = Date.now() + state.maintenanceMs;
        save();
      }
      if (Date.now() >= state.maintenanceUntil) return undefined;
      return problem("maintenance", { retryAfterSeconds: 5 });
    }),

    onGet("/api/application/updates", () => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const data = overview();
      const off = context.state().selfUpdateOff;
      for (const run of data.runs) advance(run, data, off);
      for (const node of data.nodes) {
        if (node.run === null) continue;
        const listed = data.runs.find((run) => run.id === node.run?.id);
        if (listed !== undefined) node.run = { ...listed };
      }
      save();
      return json(data);
    }),
    onPost("/api/application/updates/check", () => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const data = overview();
      data.index = { ...data.index, checked_at: now() };
      save();
      return new Response(null, { status: 202 });
    }),
    onPost("/api/application/updates/panel", async ({ request }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      if (!context.sudoActive()) return problem("sudo_required");
      const data = overview();
      if (data.self_update !== "enabled") return problem("feature_unavailable");
      const body = await request.json();
      if (data.available === null || body.version !== data.available.version) {
        return problem("validation_failed", {
          errors: [{ pointer: "/version", code: "not_available" }],
        });
      }
      if (data.runs.some((run) => run.state === "requested" || run.state === "running")) {
        return problem("update_in_progress");
      }
      if (data.preflight !== null && !data.preflight.ok) return problem("update_preflight_failed");
      const run = makeUpdateRun({
        id: context.nextId("upd"),
        from_version: data.current.version,
        to_version: body.version,
        channel: data.channel,
        state: "requested",
        step: null,
        created_at: now(),
        updated_at: now(),
        finished_at: null,
      });
      data.runs = [run, ...data.runs].slice(0, 20);
      save();
      return json(run, 202);
    }),
    onPost("/api/application/updates/nodes", async ({ request }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      if (!context.sudoActive()) return problem("sudo_required");
      const data = overview();
      const body = await request.json();
      const nodes = body.node_ids.map((id) => data.nodes.find((node) => node.node_id === id));
      if (nodes.some((node) => node === undefined)) return problem("not_found");
      if (nodes.some((node) => node?.compatibility === "outdated")) return problem("conflict");
      if (
        nodes.some((node) => node?.run?.state === "running" || node?.run?.state === "requested")
      ) {
        return problem("update_in_progress");
      }
      const runs: UpdateRun[] = [];
      for (const node of nodes) {
        if (node === undefined) continue;
        const run = makeUpdateRun({
          id: context.nextId("upd"),
          target: "node",
          node_id: node.node_id,
          from_version: node.version,
          to_version: body.version,
          channel: data.channel,
          state: "requested",
          step: null,
          created_at: now(),
          updated_at: now(),
          finished_at: null,
        });
        node.run = run;
        runs.push(run);
      }
      data.runs = [...runs, ...data.runs].slice(0, 20);
      save();
      return json({ data: runs }, 202);
    }),
    onGet("/api/application/updates/runs/{run_id}", ({ params }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const data = overview();
      const run =
        data.runs.find((candidate) => candidate.id === params.run_id) ??
        data.nodes.find((node) => node.run?.id === params.run_id)?.run ??
        undefined;
      if (run === undefined) return problem("not_found");
      advance(run, data, context.state().selfUpdateOff);
      save();
      return json(run);
    }),

    onGet("/api/application/settings/mail/status", () => {
      if (!context.signedIn()) return problem("unauthorized");
      const status: MailDeliveryStatus = context.state().mailFailing
        ? makeMailDeliveryStatus({
            failures: 3,
            paused_until: new Date(Date.now() + 15 * 60_000).toISOString(),
            error_type: "urn:halvo:problem:mail_send_failed",
            stage: "auth",
            code: 535,
            detail: "5.7.8 Username and Password not accepted",
            failed_at: "2026-11-25T07:40:00Z",
          })
        : makeMailDeliveryStatus();
      return json(status);
    }),

    onGet("/api/application/egg-index/sources", () => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const sources = context.state().sources.toSorted((a, b) => a.name.localeCompare(b.name));
      return json({ data: sources });
    }),
    onPost("/api/application/egg-index/sources", async ({ request }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const body = await request.json();
      const state = context.state();
      if (
        state.sources.length >= 32 ||
        state.sources.some((source) => source.name === body.name || source.url === body.url)
      ) {
        return problem("conflict");
      }
      if (body.url.includes("blocked")) {
        return problem("validation_failed", { errors: [{ pointer: "/url", code: "blocked" }] });
      }
      const source = makeEggIndexSource({
        id: context.nextId("eis"),
        name: body.name,
        url: body.url,
        enabled: body.enabled ?? true,
        default: false,
        state: {
          state: "never_fetched",
          fetched_at: null,
          issued_at: null,
          expires_at: null,
          egg_count: 0,
          error_code: null,
        },
        created_at: now(),
      });
      state.sources.push(source);
      save();
      return json(source, 201);
    }),
    onDelete("/api/application/egg-index/sources/{source_id}", ({ params }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const state = context.state();
      if (!state.sources.some((source) => source.id === params.source_id)) {
        return problem("not_found");
      }
      state.sources = state.sources.filter((source) => source.id !== params.source_id);
      save();
      return new Response(null, { status: 204 });
    }),
    onGet("/api/application/egg-index/eggs", ({ request }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const sourceId = new URL(request.url).searchParams.get("source_id");
      const state = context.state();
      const enabled = new Set(
        state.sources.filter((source) => source.enabled).map((source) => source.id),
      );
      const data = state.eggs
        .filter((egg) => enabled.has(egg.source_id))
        .filter((egg) => sourceId === null || egg.source_id === sourceId);
      return json({ data, next_cursor: null });
    }),
    onPost("/api/application/egg-index/eggs/{index_egg_id}/import", async ({ params, request }) => {
      const refused = guard();
      if (refused !== undefined) return refused;
      const body = await request.json();
      const state = context.state();
      const egg = state.eggs.find(
        (candidate) =>
          candidate.id === params.index_egg_id && candidate.source_id === body.source_id,
      );
      if (egg === undefined) return problem("not_found");
      const preview = context.importPreview(`https://eggs.halvo.invalid/${egg.id}.json`);
      save();
      return json(preview, 201);
    }),

    onGet("/api/setup/state", () => {
      const current = setup();
      if (current.completed) return problem("setup_completed");
      return json(setupState(current));
    }),
    onPost("/api/setup/session", async ({ request }) => {
      const current = setup();
      if (current.completed) return problem("setup_completed");
      if (!current.initialized) return problem("setup_not_initialized");
      if (current.codeFailures >= 5) return problem("rate_limited", { retryAfterSeconds: 900 });
      const body = await request.json();
      const normalized = body.code.replaceAll(/[\s-]/g, "").toUpperCase();
      if (normalized !== MOCK_SETUP_CODE.replaceAll("-", "")) {
        current.codeFailures += 1;
        save();
        return problem("setup_code_invalid");
      }
      current.session = true;
      save();
      return json(setupState(current), 201);
    }),
    onPost("/api/setup/handover", async ({ request }) => {
      const current = setup();
      if (current.completed) return problem("setup_completed");
      if (new URL(request.url).searchParams.has("token")) return problem("bad_request");
      const body = await request.json();
      if (current.handover === null || body.token !== current.handover) {
        return problem("token_invalid");
      }
      current.handover = null;
      current.session = true;
      save();
      return json(setupState(current));
    }),
    onPut("/api/setup/steps/{step}", async ({ params, request }) => {
      const current = setup();
      if (current.completed) return problem("setup_completed");
      if (!current.session) return problem("token_invalid");
      const step = params.step as SetupStep;
      const entry = current.steps.find((candidate) => candidate.step === step);
      if (entry === undefined) return problem("not_found");
      if (entry.state !== "pending") return problem("setup_step_done");
      const next = current.steps.find((candidate) => candidate.state === "pending");
      if (next?.step !== step) return problem("conflict");
      const body = await request.json();
      if (body.action === "skip") {
        if (entry.required) return problem("conflict");
        entry.state = "skipped";
        save();
        return json(setupState(current));
      }
      let handoverUrl: string | null = null;
      switch (step) {
        case "language":
          if (body.language === undefined) {
            return problem("validation_failed", {
              errors: [{ pointer: "/language", code: "required" }],
            });
          }
          context.setLocale(body.language);
          break;
        case "instance":
          if (body.domain === "fail.example.com") {
            return problem("validation_failed", {
              errors: [{ pointer: "/domain", code: "acme_failed" }],
            });
          }
          if (body.domain !== undefined && body.domain !== null) {
            // D35: the session moves to the domain origin with a one-time token.
            current.handover = MOCK_HANDOVER_TOKEN;
            handoverUrl = `https://${body.domain}/setup#token=${MOCK_HANDOVER_TOKEN}`;
          }
          break;
        case "admin":
          if (body.username === "taken") {
            return problem("validation_failed", {
              errors: [{ pointer: "/username", code: "taken" }],
            });
          }
          context.createAdmin(body.username ?? "", body.email ?? "", body.password ?? "");
          break;
        case "recovery":
          if (!current.recoveryTried) {
            current.recoveryTried = true;
            save();
            return problem("conflict");
          }
          break;
        case "master_key":
          if (!current.masterKeyTried) {
            current.masterKeyTried = true;
            save();
            return problem("conflict");
          }
          break;
        default:
          break;
      }
      entry.state = "done";
      save();
      return json(setupState(current, handoverUrl));
    }),
    onPost("/api/setup/complete", () => {
      const current = setup();
      if (current.completed) return problem("setup_completed");
      if (!current.session) return problem("token_invalid");
      if (current.steps.some((step) => step.required && step.state !== "done")) {
        return problem("conflict");
      }
      current.completed = true;
      current.session = false;
      save();
      return new Response(null, { status: 204 });
    }),
  ];
}

export { CHANGELOG, EGG_INDEX_SOURCE_ID };
