// Fixtures of the SPEC-0012 operations (TASK-0118): update overview and
// runs, egg index sources and entries, the setup state and the mail delivery
// status. Shared by the Vitest suites and the mock panel (update-setup.ts).
import type {
  EggIndexSource,
  IndexEgg,
  MailDeliveryStatus,
  NodeUpdateState,
  SetupState,
  SetupStep,
  UpdateOverview,
  UpdateRelease,
  UpdateRun,
} from "@/lib/api";

export const UPDATE_RUN_ID = "upd_01jd0000000000000000000001";
export const EGG_INDEX_SOURCE_ID = "eis_01jd0000000000000000000001";
export const THIRD_PARTY_SOURCE_ID = "eis_01jd0000000000000000000002";

/** The changelog carries markup on purpose: it must appear as text (D1, D9, T-B07). */
export const CHANGELOG = [
  "Halvo 1.1.0",
  "",
  "- Server transfers between nodes keep their backups.",
  '- <img src=x onerror="alert(1)"> is shown as text, never as markup.',
  "- **Bold** stays two asterisks.",
].join("\n");

export function makeRelease(overrides: Partial<UpdateRelease> = {}): UpdateRelease {
  return {
    version: "1.1.0",
    channel: "stable",
    released_at: "2026-11-24T09:00:00Z",
    contract_version: "v1.9",
    min_upgrade_from: "1.0.0",
    changelog: CHANGELOG,
    ...overrides,
  };
}

export function makeUpdateRun(overrides: Partial<UpdateRun> = {}): UpdateRun {
  return {
    id: UPDATE_RUN_ID,
    target: "panel",
    node_id: null,
    from_version: "1.0.0",
    to_version: "1.1.0",
    channel: "stable",
    state: "succeeded",
    step: "maintenance_off",
    failed_step: null,
    error_code: null,
    detail: null,
    requested_by: "usr_01jd0000000000000000000001",
    created_at: "2026-11-20T08:00:00Z",
    updated_at: "2026-11-20T08:04:00Z",
    finished_at: "2026-11-20T08:04:00Z",
    ...overrides,
  };
}

export function makeNodeUpdateState(overrides: Partial<NodeUpdateState> = {}): NodeUpdateState {
  return {
    node_id: "node_01jd0000000000000000000001",
    name: "node-1",
    version: "1.0.0",
    contract_version: "v1.9",
    compatibility: "current",
    online: true,
    run: null,
    ...overrides,
  };
}

export function makeUpdateOverview(overrides: Partial<UpdateOverview> = {}): UpdateOverview {
  return {
    deployment: "package",
    self_update: "enabled",
    channel: "stable",
    current: { version: "1.0.0", contract_version: "v1.9" },
    release_keys: { present: true, key_ids: ["4A1B2C3D4E5F6071", "8091A2B3C4D5E6F7"] },
    index: {
      state: "fresh",
      checked_at: "2026-11-25T06:00:00Z",
      issued_at: "2026-11-25T00:00:00Z",
      expires_at: "2026-12-20T00:00:00Z",
      error_code: null,
    },
    available: null,
    preflight: null,
    maintenance: false,
    runs: [],
    nodes: [],
    ...overrides,
  };
}

export function makeEggIndexSource(overrides: Partial<EggIndexSource> = {}): EggIndexSource {
  return {
    id: EGG_INDEX_SOURCE_ID,
    name: "Halvo",
    url: "https://eggs.halvo.invalid/index.json",
    enabled: true,
    default: true,
    state: {
      state: "signed",
      fetched_at: "2026-11-25T07:00:00Z",
      issued_at: "2026-11-25T00:00:00Z",
      expires_at: "2026-12-25T00:00:00Z",
      egg_count: 2,
      error_code: null,
    },
    created_at: "2026-11-01T00:00:00Z",
    ...overrides,
  };
}

export function makeIndexEgg(overrides: Partial<IndexEgg> = {}): IndexEgg {
  return {
    id: "paper",
    source_id: EGG_INDEX_SOURCE_ID,
    name: "Paper",
    description: "High-performance Minecraft server. <b>Plain text</b> only.",
    tags: ["minecraft", "java"],
    format: "halvo.egg/v1",
    sha256: "a".repeat(64),
    signed: true,
    ...overrides,
  };
}

const STEP_ORDER: readonly SetupStep[] = [
  "language",
  "instance",
  "admin",
  "mail",
  "recovery",
  "master_key",
  "backup_target",
  "node",
  "eggs",
];

const REQUIRED: ReadonlySet<SetupStep> = new Set(["language", "instance", "admin"]);

/** A setup state with a session whose steps before `current` are done (null: every step done). */
export function makeSetupState(
  current: SetupStep | null = "language",
  overrides: Partial<SetupState> = {},
): SetupState {
  const at = current === null ? STEP_ORDER.length : STEP_ORDER.indexOf(current);
  return {
    initialized: true,
    session: true,
    steps: STEP_ORDER.map((step, index) => ({
      step,
      state: index < at ? "done" : "pending",
      required: REQUIRED.has(step),
    })),
    current_step: current,
    session_expires_at: "2026-11-26T12:00:00Z",
    handover_url: null,
    ...overrides,
  };
}

/** The answer without a setup session: nothing but `initialized` (D19). */
export function makeAnonymousSetupState(initialized = true): SetupState {
  return {
    initialized,
    session: false,
    steps: [],
    current_step: null,
    session_expires_at: null,
    handover_url: null,
  };
}

export function makeMailDeliveryStatus(
  overrides: Partial<MailDeliveryStatus> = {},
): MailDeliveryStatus {
  return {
    failures: 0,
    paused_until: null,
    error_type: null,
    stage: null,
    code: null,
    detail: null,
    failed_at: null,
    ...overrides,
  };
}

export const SETUP_STEPS = STEP_ORDER;
