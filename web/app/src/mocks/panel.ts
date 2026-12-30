// A small in-memory stand-in for the panel and one daemon console, used only by
// the MSW-backed preview (`vite build --mode mock`) for the Playwright suite.
// Every handler is typed from the generated client; behavior follows SPEC-0001
// closely enough to drive the UI, not to replace the panel's own tests.
import type { Permission } from "@halvo/permissions";
import type { ServerMessage } from "@halvo/ws-types";
import { type HttpHandler, type WebSocketHandler, ws } from "msw";
import type { EggImportPreview, EggRecord, Node, Schemas, Server, User } from "@/lib/api";
import { FEATURE_IDS } from "@/lib/ws";
import { createAccountPreferenceHandlers } from "@/mocks/account-preferences-parity";
import {
  createActivityWebhookHandlers,
  initialWebhooks,
  type WebhookMockState,
} from "@/mocks/activity-webhooks";
import { createAdminMock } from "@/mocks/admin";
import { createBuildKnobHandlers } from "@/mocks/admin-build-knobs";
import { createEggParityHandlers } from "@/mocks/admin-eggs-parity";
import { createNodeIdentityHandlers } from "@/mocks/admin-node-identity";
import { createNodeOpsHandlers } from "@/mocks/admin-node-ops";
import { createNodePullHandlers } from "@/mocks/admin-node-pulls";
import { createAdminNodeHandlers } from "@/mocks/admin-nodes";
import { createServerLifecycleHandlers } from "@/mocks/admin-server-lifecycle";
import { createIntegrationsHandlers } from "@/mocks/admin-settings-integrations";
import { createUserActionHandlers } from "@/mocks/admin-users-actions";
import {
  type AuthMockState,
  createAuthAccountHandlers,
  initialAuth,
  loginStateFor,
} from "@/mocks/auth-account";
import { createAuthFlowHandlers } from "@/mocks/auth-flows";
import { createAvatarProviderHandlers } from "@/mocks/avatars-login-providers";
import { type BackupMockState, createBackupHandlers, initialBackups } from "@/mocks/backups";
import { createCaptchaMock } from "@/mocks/captcha";
import { replyWithConsoleExtras } from "@/mocks/console-extras";
import {
  applyConsoleSample,
  CONSOLE_SAMPLE_LINES,
  CONSOLE_SAMPLE_SCENARIO,
  consoleSampleFrames,
} from "@/mocks/console-sample";
import { CONSOLE_LIVE_SCENARIO, startLiveConsole } from "@/mocks/console-stats";
import {
  adminExtras,
  advanceDeletion,
  type CoreOpsContext,
  type CoreOpsState,
  createCoreOpsHandlers,
  grantsOf,
  initialCoreOps,
  present,
  reachable,
} from "@/mocks/core-ops";
import { longValueList, manyEggs, unreachableSources } from "@/mocks/egg-catalog";
import { createMockFiles } from "@/mocks/files";
import {
  makeAdminServer,
  makeEggRecord,
  makeEnrollment,
  makeImportPreview,
  makeNode,
  makePaperDefinition,
  makeResourceNode,
  makeResourceServer,
  makeServer,
  makeTestEggDefinition,
  makeUser,
  PAPER_EGG_ID,
  TEST_EGG_ID,
} from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";
import { createIconHandlers } from "@/mocks/icons";
import { createLastVisitHandlers, VISIT_SCENARIOS, type VisitScenario } from "@/mocks/last-visit";
import { NODE_SCENARIOS, type NodeScenario, scenarioNodes } from "@/mocks/nodes-scenarios";
import {
  createNotificationHandlers,
  initialNotifications,
  type NotificationMockState,
} from "@/mocks/notifications";
import { createParityHandlers, policyOf, setPolicy, statsFrames } from "@/mocks/parity";
import { createResourceHistoryHandlers } from "@/mocks/resource-history";
import {
  applyRopeScenario,
  ROPE_SCENARIOS,
  type RopeScenario,
} from "@/mocks/safety-rope-scenarios";
import { createLifecycleParityHandlers } from "@/mocks/schedules-backups-parity";
import {
  createScheduleDbHandlers,
  initialScheduleDb,
  type ScheduleDbMockState,
} from "@/mocks/schedules-databases";
import {
  createServerListHandlers,
  manyAllocations,
  manyServers,
  serverListEggs,
} from "@/mocks/server-list";
import { createSettingsMock } from "@/mocks/settings";
import {
  createTransferMountHandlers,
  initialTransfersMounts,
  TRANSFER_SCENARIO,
  type TransferMountMockState,
  transferTargetAllocations,
} from "@/mocks/transfers-mounts";
import {
  createUpdateSetupHandlers,
  initialUpdateSetup,
  type UpdateSetupMockState,
} from "@/mocks/update-setup";
import {
  applyUsageProfile,
  USAGE_SCENARIOS,
  type UsageScenario,
  usageFrames,
  usageProfileOf,
} from "@/mocks/usage-profiles";

export const MOCK_PASSWORD = "correct horse battery staple";

export type MockScenario =
  | "fresh"
  | "servers"
  | "empty"
  | "loading"
  | "error"
  | "owner-offline"
  | "subuser"
  | "suspended"
  | "backups-unset"
  | "databases-unset"
  | "mfa"
  | "mfa-setup"
  | "captcha-pow"
  | "captcha-limited"
  | "captcha-turnstile"
  | "captcha-recaptcha"
  | "avatars"
  | "login-providers"
  | "settings-admin"
  | "users-export"
  | "node-admin"
  | "transfers"
  | "node-maintenance"
  | "node-measured"
  | "node-outage"
  | "node-outage-several"
  | "node-recovers"
  | "node-recovered"
  | "node-calm"
  | VisitScenario
  | "updates"
  | "updates-blocked"
  | "updates-held"
  | "updates-node-off"
  | "updates-node-image"
  | "maintenance"
  | "setup"
  | "setup-uninitialized"
  | "setup-completed"
  | "notifications"
  | "features"
  | "features-subuser"
  | "hytale"
  | "hytale-viewer"
  | typeof CONSOLE_SAMPLE_SCENARIO
  | typeof CONSOLE_LIVE_SCENARIO
  | "parity"
  | "crash-restart"
  | "crash-waiting"
  | "host-restart"
  | "parity-remote"
  | "servers-one"
  | "servers-many"
  | "eggs-many"
  | "eggs-long-list"
  | "eggs-index-down"
  | NodeScenario
  | UsageScenario
  | RopeScenario;

export const MOCK_SCENARIOS: readonly MockScenario[] = [
  "fresh",
  "servers",
  "empty",
  "loading",
  "error",
  "owner-offline",
  // SPEC-0005 (TASK-0045): "player" as a subuser of Lobby; "player" owning a suspended Lobby.
  "subuser",
  "suspended",
  // SPEC-0006 (TASK-0058): the `servers` seed without backup targets and recovery words.
  "backups-unset",
  // SPEC-0007 (TASK-0065): the `servers` seed without database hosts and databases.
  "databases-unset",
  // SPEC-0009 (TASK-0088): signed out; the admin has TOTP, email codes and a passkey,
  // or must set up a first factor (auth.mfa_required covers the admin).
  "mfa",
  "mfa-setup",
  // SPEC-0009 (TASK-0154): signed out with auth.captcha = pow (the first challenge
  // request rate-limited in `captcha-limited`), turnstile or recaptcha.
  "captcha-pow",
  "captcha-limited",
  "captcha-turnstile",
  "captcha-recaptcha",
  // TASK-0601: the `servers` seed with pictures of accounts, and signed out with
  // Facebook, X and Bitbucket on the login page (avatars-login-providers.ts).
  "avatars",
  "login-providers",
  // SPEC-0010 (TASK-0095): the `servers` seed, signed in as a role holder who is
  // not root, with only the admin keys of SETTINGS_ADMIN_GRANTS.
  "settings-admin",
  // TASK-0490: the `servers` seed, signed in as a role holder who is not root,
  // with USERS_EXPORT_GRANTS (export without admin.activity.ips: IPs redacted).
  "users-export",
  // SPEC-0010 D53 (TASK-0179): the `servers` seed plus a server on node-2,
  // signed in as a role holder with NODE_ADMIN_GRANTS on node-1 only.
  "node-admin",
  // SPEC-0011 (TASK-0109): the `servers` seed plus an online node-3 with free
  // allocations, a fourth server, transfers in done, commit_failed, committing
  // and streaming (the last two in one batch) and three mounts.
  "transfers",
  // SPEC-0014 D70 (TASK-0183): the `servers` seed with node-1 in maintenance mode.
  "node-maintenance",
  // TASK-0330: the `servers` seed with node-1 in measured disk quota mode.
  "node-measured",
  // TASK-0434: the `servers` seed with node-1 silent for 14 minutes (its
  // servers unreachable) and node-2 gone (`node-outage`), or both nodes silent
  // (`node-outage-several`); in `node-recovers` node-1 answers again after
  // three reads of the node list or of one of its servers.
  "node-outage",
  "node-outage-several",
  "node-recovers",
  // TASK-0455 (SPEC-0015 D36): node-1 back for 20 min after a 14-minute outage
  // (the stored window, so the recovery line survives a reload); node-1
  // offline since before the panel started: silent for five minutes, both
  // D36 fields null (`node-calm`, AC-02b; the panel derives no open window
  // for such a gap once TASK-0459 lands), so the page shows the calm note.
  "node-recovered",
  "node-calm",
  // TASK-0455 (D37): a previous visit 10 h ago with a crash, two backups and a
  // new subuser (`visit`), nothing notable (`visit-quiet`), three days of
  // events plus a node outage (`visit-busy`), "player" as a subuser
  // (`visit-subuser`) and a failing summary (`visit-error`).
  ...VISIT_SCENARIOS,
  // SPEC-0012 (TASK-0118): the `servers` seed with an available release, a passed
  // preflight, a rolled-back run and an outdated node (`updates`); a Compose
  // install with a rolled-back index, failed preflight, failed rollback,
  // maintenance on and failing mail (`updates-blocked`); "player" signed in while
  // the first two requests answer 503 maintenance (`maintenance`); the setup
  // wizard signed out without a setup session, before `halvo setup code`, and
  // after completion.
  "updates",
  "updates-blocked",
  // TASK-0329: the `servers` seed with a panel run held after a failed
  // stability watch (TASK-0317) and maintenance mode on.
  "updates-held",
  // TASK-0327: `updates` where node-1's daemon has self-update turned off
  // (HALVOD_SELF_UPDATE=disabled): its last run was refused and every new one is.
  "updates-node-off",
  // TASK-0685: `updates` where the daemon of node-1 runs as a Docker image.
  "updates-node-image",
  "maintenance",
  "setup",
  "setup-uninitialized",
  "setup-completed",
  // SPEC-0013 (TASK-0125): the `servers` seed with 25 notifications (4 unread),
  // two admin banners (one critical) and two system banners (paused mail,
  // a node guard failure); the console of Lobby reporting all five egg
  // features after its backlog, signed in as the admin or as the subuser
  // "player" with console access only.
  "notifications",
  "features",
  "features-subuser",
  // SPEC-0013 D35 (TASK-0572): Lobby printed a Hytale sign-in link; signed in
  // as its owner, or as an admin looking at the same server of the owner.
  "hytale",
  "hytale-viewer",
  // The `servers` seed with a Paper log in the console of Lobby (console-sample.ts).
  CONSOLE_SAMPLE_SCENARIO,
  // TASK-0590: Lobby sends a sample every second, with block I/O (console-stats.ts).
  CONSOLE_LIVE_SCENARIO,
  // SPEC-0014 (TASK-0137): the `servers` seed with every parity-remainder state:
  // Lobby crash-locked with a detached console, live stats and a denied
  // "logs" folder; Survival on an outdated node; node-1 with tags, orphan
  // containers, remote settings off and no IO weight support; an egg to
  // re-import; app.units decimal for an account that follows the instance.
  "parity",
  "crash-restart",
  "crash-waiting",
  "host-restart",
  // The same, with the File API on another origin (127.0.0.1 instead of the
  // localhost preview), as on a real node: downloads must work under the
  // panel-like CSP, which lists node origins only in connect-src and
  // form-action (rv0137 H1).
  "parity-remote",
  // TASK-0278: the `servers` seed with one server (Lobby) and with twelve
  // (every state and egg family of the richer list, server-list.ts).
  "servers-one",
  "servers-many",
  // TASK-0279: the eggs page with twelve eggs over every category, and the
  // `servers` seed with every egg index source unreachable.
  "eggs-many",
  "eggs-index-down",
  // TASK-0703: the `servers` seed; the build type of the Paper egg is a list of
  // 256 values, the most a list rule holds.
  "eggs-long-list",
  // TASK-0280: the `servers` seed with 1, 3 or 12 nodes (mocks/nodes-scenarios.ts).
  ...NODE_SCENARIOS,
  // TASK-0342: the `servers` seed with Lobby's live usage idle, busy, near the
  // limits, without limits, without live values or with the node gone.
  ...USAGE_SCENARIOS,
  // TASK-0456: the restore dialog's safety rope (mocks/safety-rope-scenarios.ts).
  ...ROPE_SCENARIOS,
];

/** Both parity scenarios (SPEC-0014, TASK-0137). */
function isParity(scenario: MockScenario): boolean {
  return scenario === "parity" || scenario === "parity-remote";
}

/** The node origin of the `parity-remote` scenario: the preview on 127.0.0.1. */
export function remoteNodeOrigin(origin: string): string {
  const url = new URL(origin);
  url.hostname = url.hostname === "127.0.0.1" ? "localhost" : "127.0.0.1";
  return url.origin;
}

/** The server whose console reports every egg feature in the `features` scenarios. */
export const FEATURE_SERVER = "srv_01jd0000000000000000000001";
/** The console lines the `features` scenarios print before the events (D10 patterns). */
const FEATURE_LINES = [
  "[12:00:01] [main/WARN]: You need to agree to the EULA in order to run the server. Go to eula.txt for more info.",
  'Exception in thread "main" java.lang.UnsupportedClassVersionError: has been compiled by a more recent version of the Java Runtime',
  "<b>Invalid server login token</b>",
  "java.lang.OutOfMemoryError: unable to create native thread",
  "Error! App '740' state is 0x202 after update job.",
];

/** The sign-in code of the `hytale` scenarios (D35) and the output around it. */
const HYTALE_CODE = "KXRT-7Q2M";
const HYTALE_LINES = [
  "[2026/11/23 10:00:01   INFO]  [AuthManager] DEVICE AUTHORIZATION",
  `[2026/11/23 10:00:01   INFO]  [AuthManager] Enter code: ${HYTALE_CODE}`,
  `[2026/11/23 10:00:01   INFO]  [AuthManager] Or visit: https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=${HYTALE_CODE}`,
  "[2026/11/23 10:00:01   INFO]  [AuthManager] Waiting for authorization (expires in 900 seconds)...",
];

/** The admin grants of the `settings-admin` role holder (the mock's stand-in for authz roles). */
export const SETTINGS_ADMIN_GRANTS: readonly Permission[] = [
  "admin.settings.read",
  "admin.settings.manage",
  "admin.health.read",
  "admin.logs.read",
];

/**
 * The admin grants of the `users-export` role holder (TASK-0490): the users
 * and their roles, the export, but no admin.activity.ips and no server keys.
 */
export const USERS_EXPORT_GRANTS: readonly Permission[] = [
  "admin.users.read",
  "admin.users.export",
  "admin.roles.read",
];

/** The data exports per caller and fixed hour, own and admin together (TASK-0490). */
const EXPORT_LIMIT = 5;
const EXPORT_WINDOW_MS = 3_600_000;

/** The node-restricted role holder's node and keys (`node-admin`, D4, D27). */
export const NODE_ADMIN_NODE = "node_01jd0000000000000000000001";
export const NODE_ADMIN_GRANTS: readonly Permission[] = [
  "admin.servers.read",
  "admin.servers.suspend",
];

interface MockState {
  scenario: MockScenario;
  signedIn: boolean;
  user: User;
  nodes: Node[];
  servers: Server[];
  eggs: EggRecord[];
  previews: Record<string, EggImportPreview>;
  /** Variable values per server (the admin view). */
  values: Record<string, Record<string, string>>;
  /** GET polls left until a pending install finishes. */
  installIn: Record<string, number>;
  /** GET polls left until a pending node "enrolls". */
  enrollIn: Record<string, number>;
  /** GET polls left until a pending server is provisioned. */
  provisionIn: Record<string, number>;
  /** Remaining steps of the current power command per server. */
  power: Record<string, PowerStep[]>;
  /** GET polls left until a pending resource update is applied (SPEC-0004). */
  resourceIn: Record<string, number>;
  /** TASK-0434: reads left until a silent node answers again (absent in older saved states). */
  recoverIn?: Record<string, number>;
  counter: number;
  /** Set by the mock password change (SPEC-0003 § 6.1); MOCK_PASSWORD until then. */
  password?: string;
  /** SPEC-0005: allocations, subusers and the lifecycle fields (core-ops.ts). */
  core: CoreOpsState;
  /** SPEC-0006: backups, targets, suspicious data and recovery (backups.ts). */
  backups: BackupMockState;
  /** SPEC-0007: schedules, databases, hosts and orphans (schedules-databases.ts). */
  scheduleDb: ScheduleDbMockState;
  /** SPEC-0008: webhooks and their deliveries (activity-webhooks.ts); never a secret. */
  webhooks: WebhookMockState;
  /** SPEC-0009: sign-in steps, factors, sessions, keys and providers (auth-account.ts). */
  auth: AuthMockState;
  /** SPEC-0011: transfers, batches and mounts (transfers-mounts.ts). */
  transfers: TransferMountMockState;
  /** SPEC-0012: updates, egg index, mail status and the setup wizard (update-setup.ts). */
  updates: UpdateSetupMockState;
  /** SPEC-0013: notifications and banners (notifications.ts). */
  notifications: NotificationMockState;
  /**
   * TASK-0490: each caller's fixed one-hour window of data exports (start ms,
   * attempts), one budget for exportAccount and exportAdminUser.
   */
  exportsBy?: Record<string, { start: number; count: number }>;
}

type PowerStep = Pick<Server, "runtime_state"> & {
  status: "sent" | "accepted" | "succeeded" | "failed";
  error?: string;
};

const STORAGE_KEY = "halvo.mock-panel";
const now = () => new Date().toISOString();

/**
 * TASK-0434 (`node-recovers`): counts one read down for each silent node that
 * is due to answer again; at zero the node and its servers are back.
 */
function advanceRecovery(state: MockState): void {
  const pending = state.recoverIn;
  if (pending === undefined) return;
  for (const [nodeId, left] of Object.entries(pending)) {
    if (left > 1) {
      pending[nodeId] = left - 1;
      continue;
    }
    delete pending[nodeId];
    const seen = now();
    const node = state.nodes.find((candidate) => candidate.id === nodeId);
    if (node !== undefined) {
      // SPEC-0015 D36: the first contact after the gap stores the window.
      node.last_outage_started_at = node.last_seen_at;
      node.last_outage_ended_at = seen;
      node.status = "online";
      node.last_seen_at = seen;
    }
    for (const server of state.servers) {
      if (server.node_id !== nodeId) continue;
      server.node_online = true;
      server.node_last_seen_at = seen;
      server.runtime_state = "offline";
    }
  }
}

/**
 * SPEC-0015 D36 as the panel reads a node: while it is offline the open
 * window is derived (started = last contact, no end). A node whose fields
 * are explicitly null keeps them (`node-calm`: a silence the panel has not
 * confirmed, review B1 of TASK-0455).
 */
function nodeRead(node: Node): Node {
  if (node.status !== "offline" || node.last_seen_at === null) return node;
  if (node.last_outage_started_at === null) return node;
  return { ...node, last_outage_started_at: node.last_seen_at, last_outage_ended_at: null };
}

function initialState(scenario: MockScenario): MockState {
  const admin = makeUser();
  const owner = makeUser({
    id: "usr_01jd0000000000000000000002",
    username: "player",
    email: "player@example.com",
    root_admin: false,
  });
  const base: MockState = {
    scenario,
    signedIn: scenario !== "fresh",
    user: admin,
    nodes: [],
    servers: [],
    eggs: [testEgg()],
    previews: {},
    values: {},
    installIn: {},
    enrollIn: {},
    provisionIn: {},
    power: {},
    resourceIn: {},
    counter: 10,
    core: initialCoreOps(false),
    backups: initialBackups(false),
    scheduleDb: initialScheduleDb(false),
    webhooks: initialWebhooks(false),
    auth: initialAuth(scenario === "loading" || scenario === "error" ? scenario : "plain"),
    transfers: initialTransfersMounts(false),
    updates: initialUpdateSetup("plain"),
    notifications: initialNotifications(false),
  };
  switch (scenario) {
    case "fresh":
    case "empty":
    case "loading":
    case "error":
      return scenario === "empty" ? { ...base, nodes: [makeNode()] } : base;
    case "mfa":
    case "mfa-setup":
      return { ...base, signedIn: false, auth: initialAuth(scenario) };
    case "captcha-pow":
    case "captcha-limited":
    case "captcha-turnstile":
    case "captcha-recaptcha":
    case "login-providers":
      return { ...base, signedIn: false };
    case "avatars":
      return { ...initialState("servers"), scenario };
    case "subuser":
    case "suspended": {
      const servers = initialState("servers");
      const lobby = servers.servers[0];
      if (lobby !== undefined && scenario === "suspended") {
        lobby.owner_id = owner.id;
        lobby.suspended = true;
        lobby.runtime_state = "offline";
      }
      return { ...servers, scenario, user: owner, auth: initialAuth("plain") };
    }
    case "settings-admin":
      return {
        ...initialState("servers"),
        scenario,
        user: makeUser({
          id: "usr_01jd0000000000000000000009",
          username: "einstellungen",
          email: "einstellungen@example.com",
          root_admin: false,
        }),
        auth: initialAuth("plain"),
      };
    case "users-export":
      return {
        ...initialState("servers"),
        scenario,
        user: makeUser({
          id: "usr_01jd000000000000000000000a",
          username: "datenschutz",
          email: "datenschutz@example.com",
          root_admin: false,
        }),
        auth: initialAuth("plain"),
      };
    case "node-admin": {
      const servers = initialState("servers");
      const [first] = servers.servers;
      return {
        ...servers,
        scenario,
        servers:
          first === undefined
            ? servers.servers
            : [
                ...servers.servers,
                {
                  ...first,
                  id: "srv_01jd0000000000000000000009",
                  name: "Fremdknoten-Server",
                  node_id: "node_01jd0000000000000000000002",
                  node_online: false,
                },
              ],
        user: makeUser({
          id: "usr_01jd0000000000000000000010",
          username: "knoten",
          email: "knoten@example.com",
          root_admin: false,
        }),
        auth: initialAuth("plain"),
      };
    }
    case "backups-unset":
      return { ...initialState("servers"), scenario, backups: initialBackups(true, true) };
    case "transfers": {
      const seeded = initialState("servers");
      seeded.nodes.push(makeResourceNode(TRANSFER_SCENARIO.node));
      seeded.core.allocations.push(...transferTargetAllocations());
      seeded.servers.push(
        makeResourceServer({
          ...TRANSFER_SCENARIO.server,
          runtime_state: "offline",
          resources: null,
          effective_startup: null,
          last_exit: null,
        }),
      );
      for (const server of seeded.servers) {
        if ((TRANSFER_SCENARIO.transferring as readonly string[]).includes(server.id)) {
          server.transferring = true;
          server.runtime_state = "offline";
        }
      }
      return { ...seeded, scenario, transfers: initialTransfersMounts(true) };
    }
    case "node-maintenance": {
      const seeded = initialState("servers");
      const node = seeded.nodes[0];
      if (node !== undefined) {
        node.maintenance_mode = true;
        for (const server of seeded.servers) {
          if (server.node_id === node.id) server.node_maintenance = true;
        }
      }
      return { ...seeded, scenario };
    }
    case "node-outage":
    case "node-outage-several":
    case "node-recovers": {
      const seeded = initialState("servers");
      const [first, second] = seeded.nodes;
      const since = new Date(Date.now() - 14 * 60_000).toISOString();
      if (first !== undefined) {
        first.status = "offline";
        first.last_seen_at = since;
        // D36: while offline the read derives the ongoing window.
        first.last_outage_started_at = since;
        first.last_outage_ended_at = null;
        for (const server of seeded.servers) {
          if (server.node_id !== first.id) continue;
          server.node_online = false;
          server.node_last_seen_at = since;
          server.runtime_state = "unknown";
          server.resources = null;
        }
      }
      if (second !== undefined && scenario === "node-outage-several") {
        second.last_seen_at = new Date(Date.now() - 3 * 3_600_000).toISOString();
        second.last_outage_started_at = second.last_seen_at;
        second.last_outage_ended_at = null;
      }
      return {
        ...seeded,
        scenario,
        nodes: scenario === "node-outage-several" ? seeded.nodes : seeded.nodes.slice(0, 1),
        ...(scenario === "node-recovers" && first !== undefined
          ? { recoverIn: { [first.id]: 3 } }
          : {}),
      };
    }
    case "node-recovered":
    case "node-calm": {
      const seeded = initialState("servers");
      const [first] = seeded.nodes;
      if (first !== undefined && scenario === "node-recovered") {
        first.last_outage_started_at = new Date(Date.now() - 34 * 60_000).toISOString();
        first.last_outage_ended_at = new Date(Date.now() - 20 * 60_000).toISOString();
      }
      if (first !== undefined && scenario === "node-calm") {
        // Offline since before the panel started: no open window (review B1, TASK-0459).
        const since = new Date(Date.now() - 5 * 60_000).toISOString();
        first.status = "offline";
        first.last_seen_at = since;
        first.last_outage_started_at = null;
        first.last_outage_ended_at = null;
        for (const server of seeded.servers) {
          if (server.node_id !== first.id) continue;
          server.node_online = false;
          server.node_last_seen_at = since;
          server.runtime_state = "unknown";
          server.resources = null;
        }
      }
      return { ...seeded, scenario, nodes: seeded.nodes.slice(0, 1) };
    }
    case "visit":
    case "visit-quiet":
    case "visit-busy":
    case "visit-error":
    case "visit-subuser": {
      const seeded = initialState(scenario === "visit-subuser" ? "subuser" : "servers");
      const [first] = seeded.nodes;
      if (first !== undefined && scenario === "visit-busy") {
        // An outage inside the window: 14 minutes, two days ago.
        first.last_outage_started_at = new Date(Date.now() - 48 * 3_600_000).toISOString();
        first.last_outage_ended_at = new Date(
          Date.now() - 48 * 3_600_000 + 14 * 60_000,
        ).toISOString();
      }
      return { ...seeded, scenario, nodes: seeded.nodes.slice(0, 1) };
    }
    case "node-measured": {
      const seeded = initialState("servers");
      const node = seeded.nodes[0];
      if (node !== undefined) {
        node.disk_quota_mode = "measured";
        // The daemon's doctor check agrees with the mode (SPEC-0004 D3).
        node.checks = (node.checks ?? []).map((check) =>
          check.id === "disk_quota" ? { ...check, status: "warning" } : check,
        );
      }
      return { ...seeded, scenario };
    }
    case "updates":
    case "updates-blocked":
    case "updates-held":
    case "updates-node-off":
      return { ...initialState("servers"), scenario, updates: initialUpdateSetup(scenario) };
    case "updates-node-image": {
      const seeded = initialState("servers");
      const node = seeded.nodes[0];
      if (node !== undefined) seeded.nodes[0] = { ...node, deployment: "image" };
      return { ...seeded, scenario, updates: initialUpdateSetup("updates") };
    }
    case "maintenance": {
      const owner = initialState("subuser");
      return { ...owner, scenario, updates: initialUpdateSetup("maintenance") };
    }
    case "setup":
    case "setup-uninitialized":
    case "setup-completed":
      return { ...base, signedIn: false, updates: initialUpdateSetup(scenario) };
    case "notifications":
      return { ...initialState("servers"), scenario, notifications: initialNotifications(true) };
    case "features":
    case "features-subuser": {
      const seeded = initialState(scenario === "features" ? "servers" : "subuser");
      // The GSLT dialog sets STEAM_ACC (D12): the Paper egg gets it as a write variable.
      for (const egg of seeded.eggs) {
        const first = egg.definition.variables.find((variable) => variable.user_access === "write");
        if (egg.id !== PAPER_EGG_ID || first === undefined) continue;
        egg.definition.variables.push({
          ...first,
          env_name: "STEAM_ACC",
          name: "Steam game server login token",
          description: "",
          default: "",
          rules: { ...first.rules, type: "string", required: false, minimum: null, maximum: null },
        });
      }
      return { ...seeded, scenario };
    }
    case "hytale":
    case "hytale-viewer": {
      const seeded = initialState("servers");
      const lobby = seeded.servers.find((server) => server.id === FEATURE_SERVER);
      if (lobby !== undefined) {
        lobby.owner_id = owner.id;
        lobby.name = "Orbis-Weltenbummler-Hauptserver-mit-sehr-langem-Namen";
      }
      const viewer = scenario === "hytale" ? { user: owner, auth: initialAuth("plain") } : {};
      return { ...seeded, scenario, ...viewer };
    }
    case CONSOLE_SAMPLE_SCENARIO: {
      const seeded = initialState("servers");
      return {
        ...seeded,
        scenario,
        servers: seeded.servers.map((server) =>
          server.id === FEATURE_SERVER ? applyConsoleSample(server) : server,
        ),
      };
    }
    case "eggs-many":
      return { ...initialState("servers"), scenario, eggs: manyEggs() };
    case "eggs-long-list": {
      const seeded = initialState("servers");
      for (const egg of seeded.eggs) {
        for (const variable of egg.definition.variables) {
          if (egg.id === PAPER_EGG_ID && variable.rules.type === "enum") {
            variable.rules.values = longValueList();
          }
        }
      }
      return { ...seeded, scenario };
    }
    case "eggs-index-down": {
      const seeded = initialState("servers");
      seeded.updates.sources = unreachableSources(seeded.updates.sources);
      seeded.updates.eggs = [];
      return { ...seeded, scenario };
    }
    case CONSOLE_LIVE_SCENARIO:
      return { ...initialState("servers"), scenario };
    case "databases-unset":
      return { ...initialState("servers"), scenario, scheduleDb: initialScheduleDb(true, true) };
    case "parity-remote":
      return { ...initialState("parity"), scenario };
    case "usage-idle":
    case "usage-busy":
    case "usage-near":
    case "usage-unlimited":
    case "usage-none":
    case "usage-offline":
    case "usage-history-error": {
      const seeded = initialState("servers");
      const profile = usageProfileOf(scenario);
      return {
        ...seeded,
        scenario,
        servers: seeded.servers.map((server) =>
          profile !== undefined && server.id === FEATURE_SERVER
            ? applyUsageProfile(server, profile)
            : server,
        ),
      };
    }
    case "nodes-1":
    case "nodes-3":
    case "nodes-12":
      return { ...initialState("servers"), scenario, nodes: scenarioNodes(scenario) };
    case "crash-restart": {
      // TASK-0643: the first server crashed and the node decided to restart it.
      const seeded = initialState("servers");
      const at = new Date(Date.now() - 20_000).toISOString();
      const [crashed] = seeded.servers;
      if (crashed !== undefined) {
        Object.assign(crashed, {
          runtime_state: "offline",
          resources: null,
          crash_locked: false,
          last_crash: { at, exit_code: 1, oom: false, decision: "restarted" },
          last_exit: { reason: "exited", exit_code: 1, occurred_at: at },
        } satisfies Partial<Server>);
      }
      return { ...seeded, scenario };
    }
    case "crash-waiting":
    case "host-restart": {
      // TASK-0653: a node with NodeLink v1.13 says why the first server waits.
      const seeded = initialState("servers");
      const [waiting] = seeded.servers;
      if (waiting !== undefined) {
        Object.assign(waiting, {
          runtime_state: "offline",
          resources: null,
          pending_start:
            scenario === "host-restart"
              ? { reason: "host_restart", next_attempt_at: null }
              : {
                  reason: "crash_backoff",
                  next_attempt_at: new Date(Date.now() + 10 * 60_000).toISOString(),
                },
        } satisfies Partial<Server>);
      }
      return { ...seeded, scenario };
    }
    case "parity": {
      const seeded = initialState("servers");
      const [lobby, survival, creative] = seeded.servers;
      if (lobby !== undefined) {
        Object.assign(lobby, {
          node_outdated: false,
          crash_locked: true,
          last_crash: {
            at: "2026-11-27T08:15:00Z",
            exit_code: 137,
            oom: true,
            decision: "crash_locked",
          },
          console_detached: true,
          io_weight_state: "unsupported",
          runtime_state: "running",
        } satisfies Partial<Server>);
      }
      if (survival !== undefined) Object.assign(survival, { node_outdated: true });
      if (creative !== undefined) Object.assign(creative, { node_outdated: false });
      const [first, second] = seeded.nodes;
      if (first !== undefined) {
        Object.assign(first, {
          tags: ["eu-central", "nvme"],
          orphan_containers: [
            {
              container_id: "4f2a9c1e7b3d5a6f8e0c2b4d6a8f0e1c3b5d7a9f1e3c5b7d9f1a3c5e7b9d1f3a",
              name: "halvo-srv_01jd0000000000000000000099",
              server_id: "srv_01jd0000000000000000000099",
            },
          ],
          remote_settings_disabled: true,
          remote_settings_locked_fields: [
            "memory_reserve_mib",
            "disk_overallocation_percent",
            "backup_upload_limit_kib",
            "pids",
            "tmpfs_exec",
            "dns_servers",
            "console_lines_per_second",
            "console_backlog_lines",
            "upload_limit_mib",
            "pull_private_allowlist",
            "pull_plain_http",
            "pull_max_redirects",
          ],
          io_weight_supported: false,
        } satisfies Partial<Node>);
      }
      if (second !== undefined) {
        Object.assign(second, {
          tags: ["us-east"],
          orphan_containers: [],
          remote_settings_disabled: false,
          remote_settings_locked_fields: [],
          io_weight_supported: true,
        } satisfies Partial<Node>);
      }
      const paper = seeded.eggs.find((egg) => egg.id === PAPER_EGG_ID);
      if (paper !== undefined) paper.import_warnings = ["parser_reimport"];
      return { ...seeded, scenario };
    }
    case "servers":
      return {
        ...base,
        auth: initialAuth("filled"),
        core: initialCoreOps(true),
        backups: initialBackups(true),
        scheduleDb: initialScheduleDb(true),
        webhooks: initialWebhooks(true),
        eggs: [
          testEgg(),
          makeEggRecord(),
          makeEggRecord({
            id: "egg_01jd0000000000000000000003",
            version: 1,
            server_count: 0,
            definition: makePaperDefinition({
              name: "Minecraft-Netzwerk-Proxy-mit-Velocity-und-sehr-langem-Eggnamen",
              tags: ["proxy"],
            }),
          }),
        ],
        nodes: [
          // SPEC-0004: node-1 reports every fact; node-2 is offline and never sent them.
          // SPEC-0005: node-1 lets owners add ports from 25565–25664.
          makeResourceNode({
            auto_allocation: { enabled: true, port_start: 25565, port_end: 25664 },
          }),
          makeNode({
            id: "node_01jd0000000000000000000002",
            name: "Rechenzentrum-Frankfurt-Nord-Erweiterungsknoten-02",
            public_url: "https://node-2.example.com:8443",
            status: "offline",
            last_seen_at: "2026-11-23T08:12:00Z",
          }),
        ],
        servers: [
          makeResourceServer({ backup_limit: 10, database_limit: 5, schedule_count: 4 }),
          makeResourceServer({
            id: "srv_01jd0000000000000000000002",
            backup_limit: 0,
            database_limit: 0,
            name: "Survival-Weltenbummler-Hauptserver-mit-sehr-langem-Namen",
            runtime_state: "offline",
            limits: {
              memory_mib: 4096,
              cpu_percent: 200,
              disk_mib: 10_240,
              unlimited: { disk: true, cpu: false },
            },
            heap_mib: 3328,
            cpu: { mode: "dedicated", dedicated_cores: 1, core_indexes: [1] },
            restart_required: true,
            restart_required_fields: ["memory", "jvm"],
            resources: null,
            effective_startup: null,
            // Stopped: no container, so no CPU or memory values; storage facts stay (D74).
            applied_resources: {
              ...(makeResourceServer().applied_resources as NonNullable<
                Server["applied_resources"]
              >),
              container: null,
              cpu_mode: "dedicated",
              memory_mib: null,
              cpu_percent: null,
              cpuset: [],
              disk_mib: 10_240,
              unlimited_disk: true,
            },
            bridge_address: "srv-01jd0000000000000000000002:25565",
            last_exit: {
              reason: "out_of_memory",
              exit_code: 137,
              occurred_at: "2026-11-23T09:41:00Z",
            },
            last_command: {
              id: "cmd_01jd0000000000000000000002",
              action: "start",
              status: "failed",
              error_type: "urn:halvo:problem:start_timeout",
              created_at: "2026-11-23T09:40:00Z",
              completed_at: "2026-11-23T09:40:40Z",
            },
          }),
          makeResourceServer({
            id: "srv_01jd0000000000000000000003",
            name: "Creative",
            resources: null,
            effective_startup: null,
            last_exit: null,
            provisioning: "pending",
            runtime_state: "unknown",
          }),
        ],
      };
    case "rope-full":
    case "rope-old-node":
    case "rope-compare-failed":
    case "rope-restored":
    case "rope-not-restored":
    case "rope-restore-only": {
      const seeded = initialState(scenario === "rope-restore-only" ? "subuser" : "servers");
      applyRopeScenario(scenario, seeded);
      return { ...seeded, scenario };
    }
    case "servers-one":
    case "servers-many": {
      const seeded = initialState("servers");
      if (scenario === "servers-one") {
        return { ...seeded, scenario, servers: seeded.servers.slice(0, 1) };
      }
      return {
        ...seeded,
        scenario,
        eggs: [...seeded.eggs, ...serverListEggs()],
        servers: manyServers(seeded.servers),
        core: { ...seeded.core, allocations: [...seeded.core.allocations, ...manyAllocations()] },
      };
    }
    case "owner-offline":
      return {
        ...base,
        user: owner,
        nodes: [makeNode({ status: "offline" })],
        servers: [
          makeServer({
            owner_id: owner.id,
            node_online: false,
            node_last_seen_at: "2026-11-23T08:12:00Z",
            runtime_state: "unknown",
          }),
        ],
      };
  }
}

function testEgg(): EggRecord {
  return makeEggRecord({
    id: TEST_EGG_ID,
    version: 1,
    definition: makeTestEggDefinition(),
    source: null,
    server_count: 0,
  });
}

function load(): MockState {
  const params = new URLSearchParams(window.location.search);
  const requested = MOCK_SCENARIOS.find((scenario) => scenario === params.get("mock"));
  if (requested !== undefined) return initialState(requested);
  try {
    const stored = window.sessionStorage.getItem(STORAGE_KEY);
    if (stored !== null) {
      const parsed = JSON.parse(stored) as MockState;
      // A state saved before SPEC-0005 (SPEC-0006, SPEC-0007) has no core (backups, scheduleDb) part.
      if (
        parsed.core !== undefined &&
        parsed.backups !== undefined &&
        parsed.scheduleDb !== undefined
      ) {
        // A state saved before SPEC-0008 (TASK-0074) has no webhooks yet.
        parsed.webhooks ??= initialWebhooks(false);
        // A state saved before SPEC-0009 (TASK-0088) has no auth part yet.
        parsed.auth ??= initialAuth("plain");
        // A state saved before SPEC-0011 (TASK-0109) has no transfers and mounts yet.
        parsed.transfers ??= initialTransfersMounts(false);
        // A state saved before SPEC-0012 (TASK-0118) has no updates and setup yet.
        parsed.updates ??= initialUpdateSetup("plain");
        // A state saved before SPEC-0013 (TASK-0125) has no notifications yet.
        parsed.notifications ??= initialNotifications(false);
        return parsed;
      }
    }
  } catch {
    // Fall through to the default scenario.
  }
  return initialState("fresh");
}

function makeId(prefix: string, counter: number): string {
  return `${prefix}_01jd${String(counter).padStart(22, "0")}`;
}

function runtimeFrames(server: Server): ServerMessage {
  const state = server.runtime_state === "unknown" ? "offline" : server.runtime_state;
  return { type: "status", state };
}

/** The mock panel's handlers plus the daemon console link. */
export function createMockPanel(): { handlers: (HttpHandler | WebSocketHandler)[] } {
  const state = load();
  const save = () => {
    try {
      window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(state));
    } catch {
      // Mock state is best effort.
    }
  };
  save();

  const wsOrigin = window.location.origin.replace(/^http/, "ws");
  let usageNodeGone = false;
  const daemon = ws.link(new RegExp(`^${wsOrigin}/mock-daemon/api/servers/[^/]+/console$`));
  const clients = new Map<string, Set<(message: ServerMessage) => void>>();
  const broadcast = (serverId: string, message: ServerMessage) => {
    for (const send of clients.get(serverId) ?? []) send(message);
  };

  const unauthorized = () => problem("unauthorized");

  /** Queues the mock steps of a power command and returns its command ID. */
  function queuePower(server: Server, action: "start" | "stop" | "restart" | "kill"): string {
    state.counter += 1;
    const id = makeId("cmd", state.counter);
    server.last_command = {
      id,
      action,
      status: "pending",
      error_type: null,
      created_at: now(),
      completed_at: null,
    };
    const fails = server.name.toLowerCase().includes("fail");
    const startSteps: PowerStep[] = fails
      ? [
          { status: "accepted", runtime_state: "starting" },
          { status: "failed", runtime_state: "stopping", error: "start_timeout" },
          { status: "failed", runtime_state: "offline", error: "start_timeout" },
        ]
      : [
          { status: "sent", runtime_state: server.runtime_state },
          { status: "accepted", runtime_state: "starting" },
          { status: "succeeded", runtime_state: "running" },
        ];
    switch (action) {
      case "start":
        state.power[server.id] = startSteps;
        break;
      case "stop":
        state.power[server.id] = [
          // An offline server stays offline: the stop only cancels a waiting start.
          {
            status: "accepted",
            runtime_state: server.runtime_state === "offline" ? "offline" : "stopping",
          },
          { status: "succeeded", runtime_state: "offline" },
        ];
        break;
      case "restart":
        // D50: a restart of a running server stops, then starts; it clears the pending config.
        server.config_pending_restart = false;
        state.power[server.id] = [
          ...(server.runtime_state === "running"
            ? [{ status: "accepted" as const, runtime_state: "stopping" as const }]
            : []),
          ...startSteps.slice(1),
        ];
        break;
      case "kill":
        state.power[server.id] = [{ status: "succeeded", runtime_state: "offline" }];
        break;
    }
    return id;
  }

  function queueInstall(server: Server): string {
    state.counter += 1;
    server.install_state = "pending";
    state.installIn[server.id] = 2;
    return makeId("cmd", state.counter);
  }

  const core: CoreOpsContext = {
    core: () => state.core,
    user: () => state.user,
    signedIn: () => state.signedIn,
    servers: () => state.servers,
    nodes: () => state.nodes,
    eggs: () => state.eggs,
    values: () => state.values,
    nextId: (prefix) => {
      state.counter += 1;
      return makeId(prefix, state.counter);
    },
    save: () => save(),
    now,
    queuePower,
    queueInstall,
    adminOn: (permission, nodeId) => adminOn(permission, nodeId),
  };
  const findServer = (id: string) => reachable(core, id);

  function advanceServer(server: Server): Server {
    const provisionLeft = state.provisionIn[server.id];
    if (provisionLeft !== undefined) {
      if (provisionLeft > 0) state.provisionIn[server.id] = provisionLeft - 1;
      else {
        delete state.provisionIn[server.id];
        server.provisioning = "ready";
        server.runtime_state = "offline";
        if (server.last_command !== null) {
          server.last_command = {
            ...server.last_command,
            status: "succeeded",
            completed_at: now(),
          };
        }
      }
    }
    const installLeft = state.installIn[server.id];
    if (installLeft !== undefined && server.provisioning === "ready") {
      if (installLeft > 0) {
        state.installIn[server.id] = installLeft - 1;
        server.install_state = "running";
      } else {
        delete state.installIn[server.id];
        const fails = server.name.toLowerCase().includes("install-fail");
        server.install_state = fails ? "failed" : "succeeded";
        server.install_error_type = fails ? "urn:halvo:problem:install_failed" : null;
      }
    }
    const steps = state.power[server.id];
    const step = steps?.shift();
    if (step !== undefined && server.last_command !== null) {
      const before = server.runtime_state;
      server.runtime_state = step.runtime_state;
      const done = step.status === "succeeded" || step.status === "failed";
      // Every command that succeeds ends a waiting start (TASK-0653).
      if (step.status === "succeeded" && server.pending_start !== undefined) {
        server.pending_start = null;
      }
      server.last_command = {
        ...server.last_command,
        status: step.status,
        error_type: step.error !== undefined ? `urn:halvo:problem:${step.error}` : null,
        completed_at: done ? now() : null,
      };
      if (before !== server.runtime_state) {
        broadcast(server.id, runtimeFrames(server));
        if (server.runtime_state === "running") {
          broadcast(server.id, { type: "output", lines: ["Halvo test server ready"] });
        }
      }
      if (steps?.length === 0) delete state.power[server.id];
    }
    return server;
  }

  const admin = () => state.signedIn && state.user.root_admin;
  const summary = (egg: EggRecord) => ({
    id: egg.id,
    version: egg.version,
    name: egg.definition.name,
    tags: egg.definition.tags,
    image_count: egg.definition.images.length,
    server_count: egg.server_count,
    source_format: egg.source?.format ?? null,
    updated_at: egg.updated_at,
    icon_updated_at: egg.icon_updated_at ?? null,
  });
  const newPreview = (content: string, update_url: string | null): EggImportPreview => {
    state.counter += 1;
    const lower = content.toLowerCase();
    const definition = makePaperDefinition();
    const match = state.eggs.find((egg) => egg.definition.name === definition.name);
    const preview = makeImportPreview({
      id: makeId("eim", state.counter),
      update_url,
      match: match !== undefined ? { egg_id: match.id, version: match.version } : null,
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
      ...(lower.includes("error")
        ? {
            error_count: 1,
            issues: [
              {
                severity: "error",
                code: "startup_shell_construct",
                source_pointer: "/startup",
                target_pointer: "/startup/0/argv/0",
                detail: "Shell construct `&&` at byte offset 12; use separate arguments.",
              },
              ...makeImportPreview().issues,
            ],
          }
        : {}),
    });
    state.previews[preview.id] = preview;
    return preview;
  };

  // Requested resource updates by server, applied after a few polls (not persisted).
  const pendingUpdates: Record<string, Schemas["ServerResourcesUpdate"]> = {};

  /** Applies a pending resource update after `resourceIn` polls (SPEC-0004 § Behavior 17). */
  function advanceResources(server: Server) {
    const left = state.resourceIn[server.id];
    if (left === undefined) return;
    if (left > 0) {
      state.resourceIn[server.id] = left - 1;
      return;
    }
    delete state.resourceIn[server.id];
    const update = pendingUpdates[server.id];
    delete pendingUpdates[server.id];
    const fields: NonNullable<Server["restart_required_fields"]> = [];
    if (update?.limits != null) {
      if (update.limits.memory_mib < server.limits.memory_mib) fields.push("memory");
      server.limits = update.limits;
    }
    if (update?.cpu != null) {
      fields.push("cpuset");
      server.cpu = {
        mode: update.cpu.mode,
        dedicated_cores: update.cpu.dedicated_cores,
        core_indexes: update.cpu.mode === "dedicated" ? [2] : [],
      };
    }
    if (update?.jvm != null) fields.push("jvm");
    server.generation = (server.generation ?? 1) + 1;
    server.pending_resource_update = null;
    if (server.runtime_state === "running" && fields.length > 0) {
      server.restart_required = true;
      server.restart_required_fields = fields;
    }
  }

  function eggHandlers(): HttpHandler[] {
    return [
      onGet("/api/application/eggs", () => {
        if (!state.signedIn) return unauthorized();
        if (!admin()) return problem("forbidden");
        return json({ data: state.eggs.map(summary), next_cursor: null });
      }),
      onGet("/api/application/eggs/{egg_id}", ({ params }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const egg = state.eggs.find((candidate) => candidate.id === params.egg_id);
        return egg === undefined ? problem("not_found") : json(egg);
      }),
      onPost("/api/application/eggs", async ({ request }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const { definition } = await request.json();
        if (definition.name.trim() === "") {
          return problem("validation_failed", {
            errors: [{ pointer: "/definition/name", code: "validation_failed" }],
          });
        }
        state.counter += 1;
        const egg = makeEggRecord({
          id: makeId("egg", state.counter),
          version: 1,
          definition,
          source: null,
          server_count: 0,
          created_at: now(),
          updated_at: now(),
        });
        state.eggs.push(egg);
        save();
        return json(egg, 201);
      }),
      onPut("/api/application/eggs/{egg_id}", async ({ params, request }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const egg = state.eggs.find((candidate) => candidate.id === params.egg_id);
        if (egg === undefined) return problem("not_found");
        const body = await request.json();
        if (body.expected_version !== egg.version) return problem("conflict");
        const argv0 = body.definition.startup.findIndex((command) =>
          /(^|\/)(sh|bash)$/.test(command.argv[0] ?? ""),
        );
        if (argv0 >= 0) {
          return problem("validation_failed", {
            errors: [{ pointer: `/definition/startup/${argv0}/argv/0`, code: "validation_failed" }],
          });
        }
        egg.definition = body.definition;
        egg.version += 1;
        egg.updated_at = now();
        save();
        return json(egg);
      }),
      onDelete("/api/application/eggs/{egg_id}", ({ params }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const egg = state.eggs.find((candidate) => candidate.id === params.egg_id);
        if (egg === undefined) return problem("not_found");
        if (egg.server_count > 0) return problem("egg_in_use");
        state.eggs = state.eggs.filter((candidate) => candidate !== egg);
        save();
        return new Response(null, { status: 204 });
      }),
      onPost("/api/application/eggs/{egg_id}/refresh", ({ params }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const egg = state.eggs.find((candidate) => candidate.id === params.egg_id);
        if (egg === undefined) return problem("not_found");
        if (egg.source?.update_url == null) return problem("conflict");
        const preview = newPreview("", egg.source.update_url);
        preview.match = { egg_id: egg.id, version: egg.version };
        save();
        return json(preview, 201);
      }),
      onPost("/api/application/egg-imports", async ({ request }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const body = await request.json();
        const content = body.content ?? "";
        if (body.source_kind === "url" && (body.url ?? "").includes("blocked")) {
          return problem("egg_fetch_failed");
        }
        if (content.toLowerCase().includes("invalid")) {
          return problem("egg_source_invalid", { detail: "YAML aliases are not allowed." });
        }
        const preview = newPreview(content, body.url);
        save();
        return json(preview, 201);
      }),
      onGet("/api/application/egg-imports/{import_id}", ({ params }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const preview = state.previews[params.import_id];
        return preview === undefined ? problem("not_found") : json(preview);
      }),
      onPost("/api/application/egg-imports/{import_id}/confirm", async ({ params, request }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const preview = state.previews[params.import_id];
        if (preview === undefined) return problem("not_found");
        const body = await request.json();
        const definition = body.definition ?? preview.definition;
        if (definition === null || (body.definition === null && preview.error_count > 0)) {
          return problem("egg_import_invalid");
        }
        delete state.previews[params.import_id];
        const existing =
          preview.match !== null
            ? state.eggs.find((egg) => egg.id === preview.match?.egg_id)
            : undefined;
        if (existing !== undefined) {
          if (body.expected_version !== existing.version) return problem("conflict");
          existing.definition = definition;
          existing.version += 1;
          existing.updated_at = now();
          save();
          return json(existing, 200);
        }
        state.counter += 1;
        const egg = makeEggRecord({
          id: makeId("egg", state.counter),
          version: 1,
          definition,
          server_count: 0,
          created_at: now(),
          updated_at: now(),
        });
        state.eggs.push(egg);
        save();
        return json(egg, 201);
      }),
      onGet("/api/application/servers/{server_id}", ({ params }) => {
        if (!state.signedIn) return unauthorized();
        if (!adminOn("admin.servers.read")) return problem("forbidden");
        const server = state.servers.find((candidate) => candidate.id === params.server_id);
        // D4: another node's server does not exist for a node-restricted admin.
        if (server === undefined || !adminOn("admin.servers.read", server.node_id)) {
          return problem("not_found");
        }
        if (!advanceDeletion(core, server)) {
          save();
          return problem("not_found");
        }
        advanceServer(server);
        advanceResources(server);
        save();
        const egg = state.eggs.find((candidate) => candidate.id === server.egg_id);
        const values = state.values[server.id] ?? {};
        const installState = server.install_state ?? "succeeded";
        return json(
          makeAdminServer({
            server: present(core, server),
            ...adminExtras(core, server),
            ...policyOf(server.id),
            ...(server.heap_mib !== undefined
              ? { jvm: { mode: "auto" as const, profile: null, extra_flags: [] } }
              : {}),
            variables: (egg?.definition.variables ?? []).map((variable) => ({
              env_name: variable.env_name,
              name: variable.name,
              value: values[variable.env_name] ?? variable.default,
              user_access: variable.user_access,
            })),
            install: {
              ...makeAdminServer().install,
              state: installState,
              error_type: server.install_error_type ?? null,
              exit_code: installState === "failed" ? 3 : installState === "succeeded" ? 0 : null,
              log_truncated: false,
              log_tail:
                installState === "pending"
                  ? []
                  : [
                      "Downloading server.jar",
                      "Writing eula.txt",
                      installState === "failed" ? "exit 3" : "done",
                    ],
            },
          }),
        );
      }),
      onPatch("/api/application/servers/{server_id}/resources", async ({ params, request }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const server = state.servers.find((candidate) => candidate.id === params.server_id);
        if (server === undefined) return problem("not_found");
        if (!server.node_online) return problem("node_offline");
        const state0 = server.pending_resource_update?.state;
        if (state0 === "pending" || state0 === "uncertain") return problem("server_busy");
        const body = await request.json();
        if (body.expected_generation !== (server.generation ?? 1)) return problem("conflict");
        // SPEC-0014 D49: an IO weight alone applies at the next start (no resource command).
        if (
          body.io_weight !== undefined &&
          body.io_weight !== null &&
          body.limits === null &&
          body.cpu === null &&
          body.jvm === null
        ) {
          if (body.io_weight < 10 || body.io_weight > 1000) {
            return problem("validation_failed", {
              errors: [{ pointer: "/io_weight", code: "validation_failed" }],
            });
          }
          setPolicy(server.id, { io_weight: body.io_weight });
          if (server.io_weight_state !== "unsupported") server.io_weight_state = "pending";
          save();
          state.counter += 1;
          return json({ command_id: makeId("cmd", state.counter) }, 202);
        }
        if (body.limits !== null && body.limits.memory_mib > 60_000) {
          return problem("node_capacity_exceeded");
        }
        state.counter += 1;
        const commandId = makeId("cmd", state.counter);
        server.pending_resource_update = {
          command_id: commandId,
          state: "pending",
          error_type: null,
          requested_at: now(),
          finished_at: null,
        };
        pendingUpdates[server.id] = body;
        state.resourceIn[server.id] = 2;
        save();
        return json({ command_id: commandId }, 202);
      }),
      onPost("/api/application/servers/{server_id}/reinstall", ({ params }) => {
        if (!admin()) return state.signedIn ? problem("forbidden") : unauthorized();
        const server = state.servers.find((candidate) => candidate.id === params.server_id);
        if (server === undefined) return problem("not_found");
        if (!server.node_online) return problem("node_offline");
        if (server.provisioning !== "ready") return problem("server_not_ready");
        if (server.install_state === "pending" || server.install_state === "running") {
          return problem("server_installing");
        }
        const commandId = queueInstall(server);
        save();
        return json({ command_id: commandId }, 202);
      }),
    ];
  }

  /**
   * TASK-0490: one attempt of the caller's export budget, shared by the own
   * and the admin export (contract: five per caller and fixed hour), or the
   * 429 with Retry-After once it is used.
   */
  const spendExport = (): Response | undefined => {
    const actor = state.user.id;
    const now = Date.now();
    const windows = state.exportsBy ?? {};
    state.exportsBy = windows;
    const open = windows[actor];
    const window =
      open === undefined || now - open.start >= EXPORT_WINDOW_MS ? { start: now, count: 0 } : open;
    if (window.count >= EXPORT_LIMIT) {
      return problem("rate_limited", {
        retryAfterSeconds: Math.ceil((window.start + EXPORT_WINDOW_MS - now) / 1000),
      });
    }
    window.count += 1;
    windows[actor] = window;
    save();
    return undefined;
  };
  /** The session's admin grants: every key for root, the scenario's set for a role holder. */
  const adminCan = (permission: Permission): boolean =>
    state.user.root_admin ||
    (state.scenario === "settings-admin" && SETTINGS_ADMIN_GRANTS.includes(permission)) ||
    (state.scenario === "users-export" && USERS_EXPORT_GRANTS.includes(permission));
  /** The same per node (D27): `nodeId` undefined asks for any node. */
  const adminOn = (permission: Permission, nodeId?: string): boolean =>
    adminCan(permission) ||
    (state.scenario === "node-admin" &&
      NODE_ADMIN_GRANTS.includes(permission) &&
      (nodeId === undefined || nodeId === NODE_ADMIN_NODE));
  /** GET /api/client/account/admin-grants of the signed-in user (D53). */
  const adminGrants = (): Schemas["AccountAdminGrants"] => {
    if (state.user.root_admin) return { root: true, grants: [], auth_version: 1 };
    const scoped = (keys: readonly Permission[], nodeIds: string[] | null) =>
      keys.map((permission) => ({
        permission,
        scope: { all: nodeIds === null, node_ids: nodeIds ?? [] },
      }));
    const grants =
      state.scenario === "settings-admin"
        ? scoped(SETTINGS_ADMIN_GRANTS, null)
        : state.scenario === "users-export"
          ? scoped(USERS_EXPORT_GRANTS, null)
          : state.scenario === "node-admin"
            ? scoped(NODE_ADMIN_GRANTS, [NODE_ADMIN_NODE])
            : [];
    return { root: false, grants, auth_version: 1 };
  };
  const settings = createSettingsMock(
    core,
    () => {
      const until = state.auth.sudoUntil;
      return until !== null && Date.parse(until) > Date.now();
    },
    adminCan,
  );
  const captcha = createCaptchaMock({
    kind: () => {
      const kind = settings.value("auth.captcha");
      return kind === "pow" || kind === "turnstile" || kind === "recaptcha" ? kind : "off";
    },
    difficulty: () => Number(settings.value("auth.captcha.pow_difficulty")),
    siteKey: () =>
      String(
        settings.value(
          settings.value("auth.captcha") === "recaptcha"
            ? "auth.recaptcha.site_key"
            : "auth.turnstile.site_key",
        ),
      ),
    limitFirst: () => state.scenario === "captcha-limited",
  });

  const handlers: (HttpHandler | WebSocketHandler)[] = [
    // First: the maintenance gate of SPEC-0012 D13 answers before every other handler.
    ...createUpdateSetupHandlers({
      state: () => state.updates,
      signedIn: () => state.signedIn,
      admin: () => state.signedIn && state.user.root_admin,
      sudoActive: () => {
        const until = state.auth.sudoUntil;
        return until !== null && Date.parse(until) > Date.now();
      },
      nextId: (prefix) => {
        state.counter += 1;
        return makeId(prefix, state.counter);
      },
      save,
      importPreview: (eggUrl) => newPreview("", eggUrl),
      createAdmin: (username, email, password) => {
        state.user = makeUser({ username, email, root_admin: true });
        state.password = password;
        state.signedIn = false;
        save();
      },
      setLocale: () => undefined,
    }),
    onPost("/api/client/auth/login", async ({ request }) => {
      const body = await request.json();
      // D48: the captcha is checked before the password.
      if (!captcha.verify("login", body.captcha)) return problem("captcha_failed");
      const identifier = body.identifier.trim().toLowerCase();
      if (identifier === "locked") return problem("rate_limited", { retryAfterSeconds: 90 });
      const known = identifier === state.user.username || identifier === state.user.email;
      if (!known || body.password !== (state.password ?? MOCK_PASSWORD)) {
        return problem("invalid_credentials");
      }
      // SPEC-0009 D1: a second factor (or the setup of one under enforcement) comes next.
      const next =
        state.scenario === "mfa" || state.scenario === "mfa-setup"
          ? loginStateFor(state.auth)
          : "authenticated";
      if (next !== "authenticated") {
        state.signedIn = false;
        state.auth.pending = next;
        state.auth.pendingExpiresAt = new Date(Date.now() + 600_000).toISOString();
        save();
        return json({
          state: next,
          factors:
            next === "mfa_pending" ? ["totp" as const, "email" as const, "passkey" as const] : [],
          pending_expires_at: state.auth.pendingExpiresAt,
        });
      }
      state.signedIn = true;
      state.auth.pending = null;
      save();
      return json({ state: "authenticated" as const, user: state.user });
    }),
    onPost("/api/client/auth/logout", () => {
      if (!state.signedIn && state.auth.pending === null) return unauthorized();
      state.signedIn = false;
      state.auth.pending = null;
      state.auth.pendingExpiresAt = null;
      state.auth.sudoUntil = null;
      save();
      return new Response(null, { status: 204 });
    }),
    ...createAccountPreferenceHandlers(
      () => state.signedIn,
      () => handlers,
    ),
    ...createAvatarProviderHandlers(
      () => state.scenario,
      () => handlers,
    ),
    onGet("/api/client/account/admin-grants", () =>
      state.auth.pending !== null
        ? problem("mfa_required")
        : state.signedIn
          ? json(adminGrants())
          : unauthorized(),
    ),
    onGet("/api/client/auth/session", () =>
      state.auth.pending !== null
        ? problem("mfa_required")
        : state.signedIn
          ? json({
              user: state.user,
              expires_at: "2026-12-07T10:00:00Z",
              idle_expires_at: "2026-11-24T10:00:00Z",
            })
          : unauthorized(),
    ),

    ...createUserActionHandlers(
      core,
      () => handlers,
      adminCan,
      () => Date.parse(state.auth.sudoUntil ?? "") > Date.now(),
    ),
    ...createServerLifecycleHandlers(core, () => handlers),
    ...createNodeOpsHandlers(
      core,
      () => handlers,
      () => Date.parse(state.auth.sudoUntil ?? "") > Date.now(),
    ),
    ...createNodeIdentityHandlers(
      core,
      () => handlers,
      () => Date.parse(state.auth.sudoUntil ?? "") > Date.now(),
    ),
    ...createBuildKnobHandlers(core, () => handlers),
    ...createEggParityHandlers(core),
    ...createNodePullHandlers(core),
    ...createAdminNodeHandlers(core, () => state.scheduleDb),
    onGet("/api/application/nodes", ({ request }) => {
      if (!state.signedIn) return unauthorized();
      if (!state.user.root_admin) return problem("forbidden");
      advanceRecovery(state);
      save();
      // SPEC-0014 D20: a node must carry every listed tag (AND).
      const tags = (new URL(request.url).searchParams.get("tags") ?? "")
        .split(",")
        .filter((tag) => tag !== "");
      const data = state.nodes
        .filter((node) => tags.every((tag) => node.tags?.includes(tag)))
        .map(nodeRead);
      return json({ data, next_cursor: null });
    }),
    onPost("/api/application/nodes", async ({ request }) => {
      if (!state.signedIn) return unauthorized();
      const body = await request.json();
      if (body.name.trim() === "")
        return problem("validation_failed", {
          errors: [{ pointer: "/name", code: "validation_failed" }],
        });
      if (state.nodes.some((node) => node.name === body.name)) return problem("conflict");
      state.counter += 1;
      const node = makeNode({
        id: makeId("node", state.counter),
        name: body.name,
        public_url: body.public_url,
        status: "pending_enrollment",
        enrolled_at: null,
        last_seen_at: null,
        daemon_version: null,
      });
      state.nodes.push(node);
      state.enrollIn[node.id] = 2;
      save();
      return json(
        {
          node,
          enrollment: makeEnrollment({
            expires_at: new Date(Date.now() + 3_600_000).toISOString(),
          }),
        },
        201,
      );
    }),
    onGet("/api/application/nodes/{node_id}", ({ params }) => {
      if (!state.signedIn) return unauthorized();
      const node = state.nodes.find((candidate) => candidate.id === params.node_id);
      if (node === undefined) return problem("not_found");
      const left = state.enrollIn[node.id];
      if (left !== undefined) {
        if (left > 0) state.enrollIn[node.id] = left - 1;
        else {
          delete state.enrollIn[node.id];
          node.status = "online";
          node.enrolled_at = now();
          node.last_seen_at = now();
          node.daemon_version = "0.1.0";
        }
        save();
      }
      return json(nodeRead(node));
    }),
    onPatch("/api/application/nodes/{node_id}", async ({ params, request }) => {
      if (!state.signedIn) return unauthorized();
      if (!state.user.root_admin) return problem("forbidden");
      const node = state.nodes.find((candidate) => candidate.id === params.node_id);
      if (node === undefined) return problem("not_found");
      const body = await request.json();
      // SPEC-0014 D59, SPEC-0017 D9: a field the node keeps at its own value is refused.
      const locked = node.remote_settings_locked_fields ?? [];
      if (
        locked.some(
          (field) =>
            field in body &&
            (body as Record<string, unknown>)[field] !== null &&
            (body as Record<string, unknown>)[field] !== undefined,
        )
      ) {
        return problem("remote_settings_disabled");
      }
      if (body.tags !== undefined && body.tags !== null) {
        if (body.tags.length > 16 || body.tags.some((tag) => !/^[a-z0-9-]{1,32}$/.test(tag))) {
          return problem("validation_failed", {
            errors: [{ pointer: "/tags", code: "validation_failed" }],
          });
        }
        node.tags = [...new Set(body.tags)].sort();
      }
      const settings = node.settings ?? {
        disk_overallocation_percent: 0,
        memory_overallocation_percent: 0,
        reserved_shared_cores: 1,
        memory_reserve_mib: 1024,
      };
      // SPEC-0013 D1, D32(3) (TASK-0125): a pool over the port allocation
      // 203.0.113.6 is refused like the panel's cross-kind check.
      const pool = body.macvlan?.pool;
      if (pool?.ip_range.startsWith("203.0.113.") === true) {
        return problem("allocation_conflict");
      }
      const next = {
        ...settings,
        ...(body.macvlan !== undefined ? { macvlan: body.macvlan.pool } : {}),
        disk_overallocation_percent:
          body.disk_overallocation_percent ?? settings.disk_overallocation_percent,
        memory_overallocation_percent:
          body.memory_overallocation_percent ?? settings.memory_overallocation_percent,
        reserved_shared_cores: body.reserved_shared_cores ?? settings.reserved_shared_cores,
        memory_reserve_mib: body.memory_reserve_mib ?? settings.memory_reserve_mib,
      };
      node.settings = next;
      // SPEC-0014 D70 (TASK-0183): the maintenance mode and its server notice.
      if (typeof body.maintenance_mode === "boolean") {
        node.maintenance_mode = body.maintenance_mode;
        for (const server of state.servers) {
          if (server.node_id === node.id) server.node_maintenance = body.maintenance_mode;
        }
      }
      const allocation = node.allocation;
      if (allocation !== null && allocation !== undefined && allocation.memory_total_mib !== null) {
        const allowed = Math.floor(
          allocation.memory_total_mib * (1 + next.memory_overallocation_percent / 100) -
            next.memory_reserve_mib,
        );
        node.allocation = {
          ...allocation,
          memory_allowed_mib: allowed,
          memory_reserve_mib: next.memory_reserve_mib,
          over_allowed: allocation.memory_allocated_mib > allowed,
        };
      }
      save();
      return json(node);
    }),
    onPost("/api/application/nodes/{node_id}/enrollment-token", ({ params }) => {
      if (!state.signedIn) return unauthorized();
      const node = state.nodes.find((candidate) => candidate.id === params.node_id);
      if (node === undefined) return problem("not_found");
      state.enrollIn[node.id] = 2;
      save();
      return json(
        makeEnrollment({ expires_at: new Date(Date.now() + 3_600_000).toISOString() }),
        201,
      );
    }),

    // TASK-0587: listServers with ownership, search and paging; answers before the handler below.
    ...createServerListHandlers(core, () => state),
    onGet("/api/client/servers", () => {
      if (!state.signedIn) return unauthorized();
      if (state.scenario === "loading") return new Promise<never>(() => {});
      if (state.scenario === "error") return problem("internal");
      // D22: owned servers and memberships, never other servers (also not for root admins).
      const visible = state.servers.filter(
        (server) =>
          state.core.deletion[server.id] === undefined &&
          (server.owner_id === state.user.id ||
            (state.core.subusers[server.id] ?? []).some((sub) => sub.user_id === state.user.id)),
      );
      return json({ data: visible.map((server) => present(core, server)), next_cursor: null });
    }),
    onGet("/api/client/servers/{server_id}", ({ params }) => {
      if (!state.signedIn) return unauthorized();
      const server = findServer(params.server_id);
      if (server === undefined) return problem("not_found");
      advanceServer(server);
      if (!server.node_online) advanceRecovery(state);
      save();
      return json(present(core, server));
    }),
    onPost("/api/application/servers", async ({ request }) => {
      if (!state.signedIn) return unauthorized();
      const body = await request.json();
      if (body.name.trim().toLowerCase() === "invalid") {
        return problem("validation_failed", {
          errors: [
            { pointer: "/name", code: "validation_failed" },
            { pointer: "/limits/memory_mib", code: "validation_failed" },
          ],
        });
      }
      // SPEC-0014 D21, D65: deploy picks the online node carrying every tag;
      // "gpu" matches node-1 but it has no room, so the reasons are listed.
      let node: Node | undefined;
      if (body.deploy !== undefined) {
        if (body.node_id !== undefined) {
          return problem("validation_failed", {
            errors: [{ pointer: "/deploy", code: "validation_failed" }],
          });
        }
        const tags = body.deploy.tags;
        if (tags.includes("gpu")) {
          return problem("no_deployable_node", {
            deploy_rejections: [
              { node_id: "node_01jd0000000000000000000001", reason: "node_capacity_exceeded" },
              { node_id: "node_01jd0000000000000000000002", reason: "node_offline" },
            ],
          });
        }
        node = state.nodes.find(
          (candidate) =>
            candidate.status === "online" && tags.every((tag) => candidate.tags?.includes(tag)),
        );
        if (node === undefined) return problem("no_deployable_node", { deploy_rejections: [] });
      } else {
        node = state.nodes.find((candidate) => candidate.id === body.node_id);
      }
      if (node === undefined) return problem("not_found");
      const egg = state.eggs.find((candidate) => candidate.id === body.egg_id);
      if (body.egg !== "egg_id" || egg === undefined) {
        return problem("validation_failed", {
          errors: [{ pointer: "/egg_id", code: "validation_failed" }],
        });
      }
      state.counter += 1;
      const install =
        egg.definition.install === null || body.skip_install === true ? "skipped" : "pending";
      const server = makeServer({
        egg: egg.id === TEST_EGG_ID ? "halvo-test-server" : "egg_id",
        egg_id: egg.id,
        image_label: body.image_label ?? egg.definition.images[0]?.label ?? "",
        startup_label: body.startup_label ?? egg.definition.startup[0]?.label ?? "",
        container_port: body.container_port ?? egg.definition.default_port,
        install_state: install,
        install_error_type: null,
        id: makeId("srv", state.counter),
        name: body.name,
        node_id: node.id,
        owner_id: state.user.id,
        limits: body.limits,
        provisioning: "pending",
        runtime_state: "unknown",
        node_online: node.status === "online",
        node_last_seen_at: node.last_seen_at,
        last_command: {
          id: makeId("cmd", state.counter),
          action: "create",
          status: "sent",
          error_type: null,
          created_at: now(),
          completed_at: null,
        },
        created_at: now(),
      });
      state.servers.push(server);
      state.provisionIn[server.id] = 1;
      if (install === "pending") state.installIn[server.id] = 2;
      state.values[server.id] = Object.fromEntries(
        egg.definition.variables.map((variable) => [
          variable.env_name,
          body.variables?.find((input) => input.env_name === variable.env_name)?.value ??
            variable.default,
        ]),
      );
      egg.server_count += 1;
      save();
      return json(present(core, server), 201);
    }),
    onPost("/api/client/servers/{server_id}/power", async ({ params, request }) => {
      if (!state.signedIn) return unauthorized();
      const server = findServer(params.server_id);
      if (server === undefined) return problem("not_found");
      const { action } = await request.json();
      if (server.suspended === true) return problem("server_suspended");
      const permission =
        action === "kill" ? "server.power.stop" : (`server.power.${action}` as const);
      if (!grantsOf(core, server).includes(permission)) return problem("forbidden");
      if (server.node_maintenance === true) return problem("node_maintenance");
      if (!server.node_online) return problem("node_offline");
      if (server.provisioning !== "ready") return problem("server_not_ready");
      const starts = action === "start" || action === "restart";
      if (starts && (server.install_state === "pending" || server.install_state === "running")) {
        return problem("server_installing");
      }
      if (starts && server.install_state === "failed") return problem("server_not_ready");
      if (action === "start" && server.runtime_state === "stopping") return problem("server_busy");
      // Only while the start is open (TASK-0667).
      if (
        action === "restart" &&
        server.runtime_state === "starting" &&
        ["pending", "sent", "accepted"].includes(server.last_command?.status ?? "")
      )
        return problem("server_busy");
      const id = queuePower(server, action);
      save();
      return json({ command_id: id }, 202);
    }),
    ...eggHandlers(),
    // Before the core handlers: the SPEC-0010 user directory with its filters (D8).
    ...createAdminMock(core, {
      sudoActive: () => {
        const until = state.auth.sudoUntil;
        return until !== null && Date.parse(until) > Date.now();
      },
      mailConfigured: () => String(settings.value("mail.host")).trim() !== "",
      hasBackupTarget: () => state.backups.targets.length > 0,
      can: adminCan,
      spendExport,
    }),
    ...createIconHandlers(core),
    ...createCoreOpsHandlers(core),
    ...createResourceHistoryHandlers(core, () => state.scenario),
    ...createLifecycleParityHandlers(core, () => state),
    ...createBackupHandlers(core, () => state.backups),
    ...createScheduleDbHandlers(core, () => state.scheduleDb),
    ...createTransferMountHandlers(core, () => state.transfers),
    ...createIntegrationsHandlers({
      signedIn: () => state.signedIn,
      rootAdmin: () => state.user.root_admin,
      canRead: () => adminCan("admin.settings.read"),
      sudoActive: () => Date.parse(state.auth.sudoUntil ?? "") > Date.now(),
      settings,
      panel: () => handlers,
    }),
    ...settings.handlers,
    ...captcha.handlers,
    ...createActivityWebhookHandlers({
      core,
      scenario: () => state.scenario,
      state: () => state.webhooks,
      save,
    }),
    ...createAuthAccountHandlers({
      instanceUnits: () => {
        const value = settings.value("app.units");
        return value === "decimal" || value === "binary" ? value : undefined;
      },
      auth: () => state.auth,
      user: () => state.user,
      signedIn: () => state.signedIn,
      setSignedIn: (value) => {
        state.signedIn = value;
      },
      checkPassword: (password) => password === (state.password ?? MOCK_PASSWORD),
      setPassword: (password) => {
        state.password = password;
      },
      nextId: (prefix) => {
        state.counter += 1;
        return makeId(prefix, state.counter);
      },
      save,
      ownsServers: () => state.servers.some((server) => server.owner_id === state.user.id),
      spendExport,
    }),
    ...createNotificationHandlers({
      state: () => state.notifications,
      signedIn: () => state.signedIn,
      isAdmin: () => adminGrants().root || adminGrants().grants.length > 0,
      can: adminCan,
      nextId: (prefix) => {
        state.counter += 1;
        return makeId(prefix, state.counter);
      },
      save,
    }),
    ...createLastVisitHandlers({
      scenario: () => state.scenario,
      signedIn: () => state.signedIn,
    }),
    ...createAuthFlowHandlers({
      scenario: () => state.scenario,
      verifyCaptcha: captcha.verify,
      signedIn: () => state.signedIn,
      resetPassword: (password) => {
        state.password = password;
        state.signedIn = false;
        save();
      },
    }),
    ...createMockFiles({
      origin: window.location.origin,
      nodeOrigin: () =>
        state.scenario === "parity-remote"
          ? remoteNodeOrigin(window.location.origin)
          : window.location.origin,
      // SPEC-0014 D15: Lobby's egg denies the "logs" folder in the parity scenario.
      denied: (serverId, path) =>
        isParity(state.scenario) &&
        serverId === FEATURE_SERVER &&
        (path === "logs" || path.startsWith("logs/")),
      signedIn: () => state.signedIn,
      findServer,
      username: () => state.user.username,
      checkPassword: (password) => password === (state.password ?? MOCK_PASSWORD),
      changePassword: (password) => {
        state.password = password;
        save();
      },
    }),
    ...createParityHandlers({
      wsOrigin,
      signedIn: () => state.signedIn,
      findServer,
      findNode: (nodeId) => state.nodes.find((node) => node.id === nodeId),
      adminOn: (permission, nodeId) => adminOn(permission, nodeId),
    }),
    onPost("/api/client/servers/{server_id}/console-token", ({ params }) => {
      if (!state.signedIn) return unauthorized();
      const server = findServer(params.server_id);
      if (server === undefined) return problem("not_found");
      if (!server.node_online) return problem("node_offline");
      return json({
        token: "EXAMPLE.mock-console.token",
        expires_at: new Date(Date.now() + 600_000).toISOString(),
        socket_url: `${wsOrigin}/mock-daemon/api/servers/${server.id}/console`,
      });
    }),

    daemon.addEventListener("connection", ({ client }) => {
      const serverId = client.url.pathname.split("/")[4] ?? "";
      // TASK-0342: in `usage-offline` the node is gone after the first
      // connection's samples, so every later connection fails.
      if (usageNodeGone && serverId === FEATURE_SERVER) {
        client.close(1011, "node unreachable");
        return;
      }
      const send = (message: ServerMessage) => client.send(JSON.stringify(message));
      let authed = false;
      client.addEventListener("message", (event) => {
        if (typeof event.data !== "string") return;
        const message = JSON.parse(event.data) as { type: string; token?: string; line?: string };
        const server = state.servers.find((candidate) => candidate.id === serverId);
        if (server === undefined) {
          client.close(4410, "gone");
          return;
        }
        if (message.type === "auth") {
          send({
            type: "auth_ok",
            expires_at: new Date(Date.now() + 600_000).toISOString(),
            perms: ["console.command"],
          });
          if (!authed) {
            authed = true;
            send(runtimeFrames(server));
            const sample =
              state.scenario === CONSOLE_SAMPLE_SCENARIO && server.id === FEATURE_SERVER;
            if (server.runtime_state === "running")
              send({
                type: "output",
                lines: sample ? [...CONSOLE_SAMPLE_LINES] : ["Halvo test server ready"],
              });
            if (sample) for (const frame of consoleSampleFrames()) send(frame);
            // SPEC-0014 D2, D57: the parity scenario's detached console and live samples.
            if (isParity(state.scenario) && server.id === FEATURE_SERVER) {
              send({ type: "console_state", state: "detached" });
              for (const frame of statsFrames()) send(frame);
            }
            if (state.scenario === CONSOLE_LIVE_SCENARIO && server.id === FEATURE_SERVER)
              startLiveConsole(client);
            // TASK-0342: ten minutes of samples for the `usage-*` scenarios.
            const usage = usageProfileOf(state.scenario);
            if (usage !== undefined && server.id === FEATURE_SERVER) {
              for (const frame of usageFrames(usage)) send(frame);
              if (usage === "offline") {
                usageNodeGone = true;
                setTimeout(() => client.close(1011, "node unreachable"), 300);
              }
            }
            // SPEC-0013 D11, D34: the detected features follow the backlog on every connect.
            if (
              (state.scenario === "features" || state.scenario === "features-subuser") &&
              server.id === FEATURE_SERVER
            ) {
              send({ type: "output", lines: FEATURE_LINES });
              for (const feature of FEATURE_IDS) {
                // The Hytale sign-in has its own scenarios.
                if (feature !== "hytale_oauth") send({ type: "feature_detected", feature });
              }
            }
            if (
              (state.scenario === "hytale" || state.scenario === "hytale-viewer") &&
              server.id === FEATURE_SERVER
            ) {
              send({ type: "output", lines: HYTALE_LINES });
              send({
                type: "feature_detected",
                feature: "hytale_oauth",
                params: { user_code: HYTALE_CODE },
              });
            }
            const set = clients.get(serverId) ?? new Set();
            set.add(send);
            clients.set(serverId, set);
          }
          return;
        }
        if (!authed) {
          client.close(4401, "auth required");
          return;
        }
        if (message.type === "command" && typeof message.line === "string") {
          if (server.runtime_state !== "running" && server.runtime_state !== "starting") {
            send({ type: "error", code: "server_not_running", message: "server is not running" });
            return;
          }
          if (message.line === "colors") {
            const esc = String.fromCharCode(27);
            send({
              type: "output",
              lines: [
                `${esc}[31mred text${esc}[0m`,
                `${esc}[38;2;255;0;0mtruecolor red${esc}[0m`,
                `${esc}[38;5;33mpalette blue${esc}[0m`,
                `${esc}[1mbold text${esc}[0m ${esc}[3mitalic text${esc}[0m ${esc}[4munderlined text${esc}[0m`,
                `${esc}[7minverse text${esc}[0m`,
              ],
            });
            return;
          }
          if (message.line === "flood") {
            send({
              type: "output",
              lines: Array.from({ length: 20 }, (_, index) => `line ${index + 1}`),
            });
            send({ type: "notice", code: "output_dropped", count: 120 });
            return;
          }
          // TASK-0433 (coordinator-approved): an unexpected stop for the console's
          // crash summary: an error line, then the server goes offline with exit code 1.
          if (message.line === "crash") {
            broadcast(server.id, {
              type: "output",
              lines: [
                "[12:00:01 WARN]: Can't keep up! Is the server overloaded?",
                "[12:00:02 ERROR]: Encountered an unexpected exception java.lang.IllegalStateException",
                "Stopping server",
              ],
            });
            server.runtime_state = "offline";
            server.last_exit = { reason: "exited", exit_code: 1, occurred_at: now() };
            save();
            broadcast(server.id, runtimeFrames(server));
            return;
          }
          if (replyWithConsoleExtras(message.line, send)) return;
          send({ type: "output", lines: [`echo: ${message.line}`] });
        }
      });
      client.addEventListener("close", () => {
        clients.get(serverId)?.delete(send);
      });
    }),
  ];

  return { handlers };
}
