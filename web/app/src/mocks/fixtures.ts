// Typed example data built from the generated schemas. None of these values is a
// real credential: tokens are visibly fake (SPEC-0001 § Secret storage).
import type { components, daemonComponents } from "@halvo/api-client";
import { allPermissions, type Permission, permissions } from "@halvo/permissions";
import type { ServerMessage } from "@halvo/ws-types";
import type {
  Account,
  AdminServer,
  ConsoleToken,
  EggDefinition,
  EggImportPreview,
  EggRecord,
  EggSummary,
  EggVariable,
  Enrollment,
  LastCommand,
  Node,
  Server,
  Session,
  User,
} from "@/lib/api";

export const FIXED_NOW = "2026-11-23T10:00:00Z";

export function makeUser(overrides: Partial<User> = {}): User {
  return {
    id: "usr_01jd0000000000000000000001",
    username: "admin",
    email: "admin@example.com",
    root_admin: true,
    ...overrides,
  };
}

/** SPEC-0009: the account of `makeUser()` (password, confirmed email). */
export function makeAccount(overrides: Partial<Account> = {}): Account {
  return {
    ...makeUser(),
    email_verified: true,
    has_password: true,
    timezone: "Europe/Berlin",
    language: "en",
    preferences: {
      navigation: "sidebar",
      console_font_family: "system",
      console_font_size: 14,
      console_scrollback: 5000,
      graph_period_minutes: 5,
      units: null,
    },
    security_notices: true,
    sftp: { password_login: true },
    created_at: "2026-11-01T12:00:00Z",
    ...overrides,
  };
}

export function makeSession(user: User = makeUser()): Session {
  return {
    user,
    expires_at: "2026-12-07T10:00:00Z",
    idle_expires_at: "2026-11-24T10:00:00Z",
  };
}

export function makeNode(overrides: Partial<Node> = {}): Node {
  return {
    id: "node_01jd0000000000000000000001",
    name: "node-1",
    public_url: "https://node-1.example.com:8443",
    status: "online",
    enrolled_at: "2026-11-23T09:00:00Z",
    last_seen_at: "2026-11-23T09:59:50Z",
    daemon_version: "0.1.0",
    ...overrides,
  };
}

export function makeEnrollment(overrides: Partial<Enrollment> = {}): Enrollment {
  const token = "halvo_enroll_EXAMPLE-NOT-A-REAL-TOKEN_0000";
  return {
    token,
    expires_at: "2026-11-23T11:00:00Z",
    command: `halvod enroll --panel https://panel.example.com --token ${token}`,
    ...overrides,
  };
}

export function makeLastCommand(overrides: Partial<LastCommand> = {}): LastCommand {
  return {
    id: "cmd_01jd0000000000000000000001",
    action: "start",
    status: "pending",
    error_type: null,
    created_at: FIXED_NOW,
    completed_at: null,
    ...overrides,
  };
}

export function makeServer(overrides: Partial<Server> = {}): Server {
  return {
    id: "srv_01jd0000000000000000000001",
    name: "Lobby",
    node_id: "node_01jd0000000000000000000001",
    owner_id: "usr_01jd0000000000000000000001",
    egg: "halvo-test-server",
    limits: { memory_mib: 1024, cpu_percent: 100, disk_mib: 2048 },
    provisioning: "ready",
    provisioning_error_type: null,
    runtime_state: "offline",
    node_online: true,
    node_last_seen_at: "2026-11-23T09:59:50Z",
    last_command: null,
    created_at: "2026-11-23T09:30:00Z",
    // SPEC-0005: the panel always sends these; the default caller is the owner.
    description: "",
    primary_allocation: null,
    suspended: false,
    access: "owner",
    subuser_id: null,
    effective_permissions: [...OWNER_PERMISSIONS],
    config_pending_restart: false,
    ...overrides,
  };
}

/** Every server-scope catalog key: what an owner or a root admin holds (SPEC-0005 D15). */
export const OWNER_PERMISSIONS: readonly Permission[] = allPermissions.filter(
  (key) => permissions[key].scope === "server",
);

export function makeConsoleToken(overrides: Partial<ConsoleToken> = {}): ConsoleToken {
  return {
    token: "EXAMPLE.console.token",
    expires_at: "2026-11-23T10:10:00Z",
    socket_url: "wss://node-1.example.com:8443/api/servers/srv_01jd0000000000000000000001/console",
    ...overrides,
  };
}

/** A console session as the daemon sends it (SPEC-0001 § Behavior 6). */
export const consoleSessionFrames: readonly ServerMessage[] = [
  { type: "auth_ok", expires_at: "2026-11-23T10:10:00Z", perms: ["console.command"] },
  { type: "status", state: "running" },
  { type: "output", lines: ["Halvo test server ready", "echo: earlier line"] },
  { type: "notice", code: "output_dropped", count: 42 },
  { type: "error", code: "server_not_running", message: "server is not running" },
];

export const TEST_EGG_ID = "egg_01jd0000000000000000000001";
export const PAPER_EGG_ID = "egg_01jd0000000000000000000002";

export function makeVariable(overrides: Partial<EggVariable> = {}): EggVariable {
  return {
    env_name: "MINECRAFT_VERSION",
    name: "Minecraft version",
    description: "The game version to install.",
    default: "latest",
    user_access: "write",
    rules: {
      type: "string",
      required: true,
      min_length: 1,
      max_length: 20,
      patterns: ["^[a-z0-9.]+$"],
      minimum: null,
      maximum: null,
      true_value: null,
      false_value: null,
      values: [],
    },
    ...overrides,
  };
}

/** The migrated M1 test egg (SPEC-0002 D18). */
export function makeTestEggDefinition(overrides: Partial<EggDefinition> = {}): EggDefinition {
  return {
    format: "halvo.egg/v1",
    name: "Halvo test server",
    author: "Halvo",
    description: "The built-in M1 test server.",
    tags: ["test"],
    features: [],
    images: [{ label: "m1", ref: "docker.io/halvo/test-server:m1" }],
    startup: [{ label: "Default", argv: ["/halvo-test-server"] }],
    default_port: 25565,
    stop: { kind: "command", signal: null, command: "stop" },
    stop_timeout_seconds: 30,
    startup_timeout_seconds: 60,
    started: { substrings: ["Halvo test server ready"], regexes: [], strip_ansi: false },
    config_files: [],
    install: null,
    variables: [],
    file_denylist: [],
    ...overrides,
  };
}

/** A Paper-like egg with one variable of every rule type. */
export function makePaperDefinition(overrides: Partial<EggDefinition> = {}): EggDefinition {
  return {
    format: "halvo.egg/v1",
    name: "Paper",
    author: "parker@example.com",
    description: "High performance Minecraft server.",
    tags: ["minecraft", "paper"],
    features: ["eula", "java_version"],
    images: [
      { label: "Java 21", ref: "ghcr.io/pterodactyl/yolks:java_21" },
      { label: "Java 17", ref: "ghcr.io/pterodactyl/yolks:java_17" },
    ],
    startup: [
      {
        label: "Default",
        argv: ["java", "-Xms128M", "-Xmx{{server.memory_mib}}M", "-jar", "{{var.SERVER_JARFILE}}"],
      },
      { label: "Aikar flags", argv: ["java", "-XX:+UseG1GC", "-jar", "{{var.SERVER_JARFILE}}"] },
    ],
    default_port: 25565,
    stop: { kind: "command", signal: null, command: "stop" },
    stop_timeout_seconds: 30,
    startup_timeout_seconds: 300,
    started: { substrings: [")! For help, type "], regexes: [], strip_ansi: true },
    config_files: [
      {
        path: "server.properties",
        parser: "properties",
        create: true,
        edits: [
          {
            key: "server-port",
            value: "{{server.container_port}}",
            type: "auto",
            when_current_equals: null,
          },
        ],
      },
    ],
    install: {
      image: "ghcr.io/pterodactyl/installers:alpine",
      shell: "ash",
      script: "#!/bin/ash\ncd /mnt/server\necho <b>installing</b>\n",
      timeout_seconds: 1800,
    },
    variables: [
      makeVariable({
        env_name: "SERVER_JARFILE",
        name: "Server jar file",
        description: "The jar to run.",
        default: "server.jar",
        user_access: "read",
        rules: {
          type: "string",
          required: true,
          min_length: 5,
          max_length: 64,
          patterns: ["\\.jar$"],
          minimum: null,
          maximum: null,
          true_value: null,
          false_value: null,
          values: [],
        },
      }),
      makeVariable({
        env_name: "MAX_PLAYERS",
        name: "Max players",
        description: "",
        default: "20",
        user_access: "write",
        rules: {
          type: "integer",
          required: false,
          min_length: null,
          max_length: null,
          patterns: [],
          minimum: 1,
          maximum: 500,
          true_value: null,
          false_value: null,
          values: [],
        },
      }),
      makeVariable({
        env_name: "MINECRAFT_EULA",
        name: "Accept EULA",
        description: "",
        default: "false",
        user_access: "write",
        rules: {
          type: "boolean",
          required: true,
          min_length: null,
          max_length: null,
          patterns: [],
          minimum: null,
          maximum: null,
          true_value: "true",
          false_value: "false",
          values: [],
        },
      }),
      makeVariable({
        env_name: "BUILD_TYPE",
        name: "Build type",
        description: "",
        default: "stable",
        user_access: "write",
        rules: {
          type: "enum",
          required: true,
          min_length: null,
          max_length: null,
          patterns: [],
          minimum: null,
          maximum: null,
          true_value: null,
          false_value: null,
          values: ["stable", "experimental"],
        },
      }),
      makeVariable({
        env_name: "RCON_PASSWORD",
        name: "RCON password",
        description: "",
        default: "",
        user_access: "hidden",
        rules: {
          type: "string",
          required: false,
          min_length: null,
          max_length: 64,
          patterns: [],
          minimum: null,
          maximum: null,
          true_value: null,
          false_value: null,
          values: [],
        },
      }),
    ],
    file_denylist: [],
    ...overrides,
  };
}

export function makeEggRecord(overrides: Partial<EggRecord> = {}): EggRecord {
  return {
    id: PAPER_EGG_ID,
    version: 3,
    definition: makePaperDefinition(),
    source: {
      format: "PTDL_v2",
      source_uuid: null,
      update_url: "https://eggs.example.com/paper.json",
      sha256: "a".repeat(64),
      imported_at: "2026-11-22T12:00:00Z",
    },
    server_count: 2,
    created_at: "2026-11-22T12:00:00Z",
    updated_at: "2026-11-23T09:00:00Z",
    ...overrides,
  };
}

export function makeEggSummary(overrides: Partial<EggSummary> = {}): EggSummary {
  return {
    id: PAPER_EGG_ID,
    version: 3,
    name: "Paper",
    tags: ["minecraft", "paper"],
    image_count: 2,
    server_count: 2,
    source_format: "PTDL_v2",
    updated_at: "2026-11-23T09:00:00Z",
    ...overrides,
  };
}

export function makeImportPreview(overrides: Partial<EggImportPreview> = {}): EggImportPreview {
  return {
    id: "eim_01jd0000000000000000000001",
    format: "PTDL_v2",
    encoding: "json",
    sha256: "b".repeat(64),
    source_uuid: null,
    update_url: "https://eggs.example.com/paper.json",
    definition: makePaperDefinition(),
    issues: [
      {
        severity: "info",
        code: "placeholder_rewritten",
        source_pointer: "/startup",
        target_pointer: "/startup/0/argv/2",
        detail: "{{SERVER_MEMORY}} was rewritten to {{server.memory_mib}}.",
      },
      {
        severity: "warning",
        code: "parser_unsupported",
        source_pointer: "/config/files/config.yml",
        target_pointer: null,
        detail: "The parser ini is not supported; the entry was dropped.",
      },
    ],
    issues_truncated: false,
    error_count: 0,
    warning_count: 1,
    match: null,
    expires_at: "2099-01-01T00:00:00Z",
    ...overrides,
  };
}

export function makeAdminServer(overrides: Partial<AdminServer> = {}): AdminServer {
  return {
    server: makeServer({
      egg: "egg_id",
      egg_id: PAPER_EGG_ID,
      image_label: "Java 21",
      startup_label: "Default",
      container_port: 25565,
      install_state: "failed",
      install_error_type: "urn:halvo:problem:install_failed",
    }),
    variables: [
      {
        env_name: "SERVER_JARFILE",
        name: "Server jar file",
        value: "server.jar",
        user_access: "read",
      },
      {
        env_name: "RCON_PASSWORD",
        name: "RCON password",
        value: "EXAMPLE-hidden-value",
        user_access: "hidden",
      },
    ],
    install: {
      state: "failed",
      attempt_command_id: "cmd_01jd0000000000000000000009",
      error_type: "urn:halvo:problem:install_failed",
      exit_code: 3,
      started_at: "2026-11-23T09:50:00Z",
      finished_at: "2026-11-23T09:51:00Z",
      log_tail: ["Downloading paper.jar", "<script>alert(1)</script>", "exit 3"],
      log_truncated: true,
    },
    ...overrides,
  };
}

// --- SPEC-0003 files (TASK-0025) -------------------------------------------------

export type FilesToken = components["schemas"]["FilesToken"];
export type SftpDetails = components["schemas"]["SftpDetails"];
type DaemonSchemas = daemonComponents["schemas"];
export type FileEntry = DaemonSchemas["Entry"];
export type EntryList = DaemonSchemas["EntryList"];
export type FileOperation = DaemonSchemas["FileOperation"];

export const NODE_ORIGIN = "https://node-1.example.com:8443";

export function makeFilesToken(overrides: Partial<FilesToken> = {}): FilesToken {
  const access = overrides.access ?? "read";
  return {
    token: `EXAMPLE.mock-files-${access}.token`,
    expires_at: "2026-11-23T10:10:00Z",
    access,
    perms:
      access === "read"
        ? ["files.read_content"]
        : ["files.create", "files.update", "files.delete", "files.archive", "files.read_content"],
    base_url: `${NODE_ORIGIN}/api/servers/srv_01jd0000000000000000000001/fs`,
    ...overrides,
  };
}

export function makeEntry(overrides: Partial<FileEntry> = {}): FileEntry {
  return {
    name: "server.properties",
    type: "file",
    size: 1_234,
    mode: "0644",
    modified_at: "2026-11-23T09:30:00Z",
    addressable: true,
    ...overrides,
  };
}

export function makeEntryList(overrides: Partial<EntryList> = {}): EntryList {
  return {
    path: ".",
    entries: [
      makeEntry({ name: "world", type: "directory", size: 4096, mode: "0755" }),
      makeEntry(),
      makeEntry({ name: "backup.zip", size: 5_000_000 }),
    ],
    truncated: false,
    usage: {
      used_bytes: 512 * 1024 * 1024,
      quota_bytes: 10 * 1024 * 1024 * 1024,
      reconciled_at: "2026-11-23T09:55:00Z",
    },
    ...overrides,
  };
}

export function makeOperation(overrides: Partial<FileOperation> = {}): FileOperation {
  return {
    id: "fop_01jd0000000000000000000001",
    kind: "extract",
    state: "queued",
    progress: { entries: 0, processed_bytes: 0, total_bytes: null },
    skipped_entries: 0,
    error_type: null,
    created_at: FIXED_NOW,
    finished_at: null,
    ...overrides,
  };
}

export function makeSftpDetails(overrides: Partial<SftpDetails> = {}): SftpDetails {
  return {
    enabled: true,
    host: "node-1.example.com",
    port: 2022,
    username: "admin.srv_01jd0000000000000000000001",
    host_key_fingerprint: "SHA256:EXAMPLEnotARealFingerprint0000000000000000000",
    ...overrides,
  };
}

// SPEC-0004 (TASK-0034): a node and a server with every resource field a
// v1.3 daemon reports, for the node page, the server page and the forms.
const MIB = 1024 * 1024;
const GIB = 1024 * MIB;

export function makeResourceNode(overrides: Partial<Node> = {}): Node {
  return makeNode({
    userns_remap: true,
    disk_quota_mode: "project_quota",
    userland_proxy: "disabled",
    transparent_huge_pages: "madvise",
    cpu_burst_supported: true,
    docker_data_root_separate: true,
    servers_dir_separate: true,
    legacy_volume_count: 0,
    checks: [
      { id: "disk_quota", status: "ok" },
      { id: "docker_data_root", status: "ok" },
      { id: "userland_proxy", status: "ok" },
      { id: "transparent_huge_pages", status: "ok" },
      { id: "cgroup", status: "ok" },
      { id: "legacy_volumes", status: "ok" },
      { id: "memory", status: "ok" },
    ],
    cpu_cores: [
      {
        index: 0,
        logical_cpus: [0, 4],
        server_id: null,
        desired: false,
        running: false,
        contention_acknowledged: false,
      },
      {
        index: 1,
        logical_cpus: [1, 5],
        server_id: "srv_01jd0000000000000000000002",
        desired: true,
        running: true,
        contention_acknowledged: true,
      },
      {
        index: 2,
        logical_cpus: [2, 6],
        server_id: null,
        desired: false,
        running: false,
        contention_acknowledged: false,
      },
      {
        index: 3,
        logical_cpus: [3, 7],
        server_id: null,
        desired: false,
        running: false,
        contention_acknowledged: false,
      },
    ],
    usage: {
      sampled_at: "2026-11-23T09:59:40Z",
      cpu_pressure_avg10: 3.5,
      cpu_pressure_avg60: 2.1,
      memory_available_bytes: 22 * GIB,
      data_capacity_bytes: 500 * GIB,
      data_free_bytes: 410 * GIB,
      data_committed_bytes: 60 * GIB,
      reserve_monitor_tripped: false,
    },
    settings: {
      disk_overallocation_percent: 0,
      memory_overallocation_percent: 0,
      reserved_shared_cores: 1,
      memory_reserve_mib: 1024,
    },
    migrations: [],
    allocation: {
      disk_allocated_bytes: 120 * GIB,
      disk_allowed_bytes: 480 * GIB,
      disk_used_bytes: 90 * GIB,
      memory_allocated_mib: 12_288,
      memory_allowed_mib: 31_744,
      memory_reserve_mib: 1024,
      memory_total_mib: 32_768,
      unlimited_disk_servers: 0,
      over_allowed: false,
    },
    ...overrides,
  });
}

export function makeResourceServer(overrides: Partial<Server> = {}): Server {
  return makeServer({
    runtime_state: "running",
    limits: { memory_mib: 8192, cpu_percent: 400, disk_mib: 20_480 },
    egg: "egg_id",
    egg_id: PAPER_EGG_ID,
    image_label: "Java 21",
    startup_label: "Default",
    container_port: 25565,
    install_state: "succeeded",
    install_error_type: null,
    generation: 3,
    restart_required: false,
    restart_required_fields: [],
    pending_resource_update: null,
    applied_resources: {
      container: { id: "c0ffee0123456789", started_at: "2026-11-23T09:31:00Z" },
      cpu_mode: "shared",
      memory_mib: 8192,
      cpu_percent: 400,
      unlimited_cpu: false,
      cpuset: [0, 2, 3, 4, 6, 7],
      disk_mib: 20_480,
      unlimited_disk: false,
      disk_quota_mode: "project_quota",
      migration_phase: null,
      quota_generation: 3,
      cpu_generation: 3,
      memory_generation: 3,
      config_hash: "a".repeat(64),
      update_open: false,
      reported_at: "2026-11-23T09:59:40Z",
    },
    quota_repair_pending: false,
    storage_migration: null,
    heap_mib: 6963,
    cpu: { mode: "shared", dedicated_cores: null, core_indexes: [] },
    bridge_address: "srv-01jd0000000000000000000001:25565",
    last_exit: null,
    effective_startup: {
      argv: [
        "java",
        "-XX:+UseG1GC",
        "-XX:+ParallelRefProcEnabled",
        "-XX:MaxGCPauseMillis=200",
        "-Xms6963M",
        "-Xmx6963M",
        "-XX:ActiveProcessorCount=4",
        "-XX:+UseTransparentHugePages",
        "-jar",
        "server.jar",
        "nogui",
      ],
      argv_truncated: false,
      jvm: {
        profile: "g1-aikar",
        heap_mib: 6963,
        active_processor_count: 4,
        transparent_huge_pages: true,
        java_major: 21,
        profiles_version: 1,
      },
      cpuset: [0, 2, 3, 4, 6, 7],
      observed_at: "2026-11-23T09:31:05Z",
    },
    resources: {
      sampled_at: "2026-11-23T09:59:40Z",
      window_seconds: 30,
      cpu_usage_percent: 182.4,
      cpu_throttled_percent: 0,
      cpu_throttled_ms: 0,
      cpu_bursts: 2,
      memory_bytes: 5 * GIB,
      memory_limit_bytes: 8 * GIB,
      oom_kills: 0,
      disk_used_bytes: 6 * GIB,
      disk_quota_bytes: 20 * GIB,
      disk_state: "ok",
      disk_source: "quota",
      disk_measured_at: "2026-11-23T09:59:40Z",
      cpu_burst: "enabled",
    },
    ...overrides,
  });
}

// --- SPEC-0005 core operations (TASK-0045) ---------------------------------------

type Spec5 = components["schemas"];
export type Allocation = Spec5["Allocation"];
export type ServerAllocation = Spec5["ServerAllocation"];
export type Subuser = Spec5["Subuser"];
export type ServerStartup = Spec5["ServerStartup"];
export type StartupVariable = Spec5["StartupVariable"];
export type AdminServerListItem = Spec5["AdminServerListItem"];
export type UserDirectoryEntry = Spec5["UserDirectoryEntry"];

export function makeAllocation(overrides: Partial<Allocation> = {}): Allocation {
  return {
    id: "alloc_01jd0000000000000000000001",
    node_id: "node_01jd0000000000000000000001",
    ip: "203.0.113.5",
    port: 25565,
    alias: "play.example.com",
    server_id: null,
    server_name: null,
    held_by_server_id: null,
    notes: null,
    primary: false,
    ...overrides,
  };
}

export function makeServerAllocation(overrides: Partial<ServerAllocation> = {}): ServerAllocation {
  return {
    id: "alloc_01jd0000000000000000000001",
    ip: "203.0.113.5",
    port: 25565,
    alias: "play.example.com",
    notes: null,
    primary: true,
    running: false,
    ...overrides,
  };
}

export function makeSubuser(overrides: Partial<Subuser> = {}): Subuser {
  return {
    id: "sub_01jd0000000000000000000001",
    email: "helper@example.com",
    permissions: ["server.console.read", "server.console.command"],
    created_at: "2026-11-23T09:40:00Z",
    updated_at: "2026-11-23T09:40:00Z",
    ...overrides,
  };
}

export function makeStartupVariable(overrides: Partial<StartupVariable> = {}): StartupVariable {
  return {
    env_name: "MINECRAFT_VERSION",
    name: "Minecraft version",
    description: "The game version to install.",
    value: "1.21.4",
    user_access: "write",
    rules: {
      type: "string",
      required: true,
      min_length: 1,
      max_length: 32,
      patterns: [],
      minimum: null,
      maximum: null,
      true_value: null,
      false_value: null,
      values: [],
    },
    ...overrides,
  };
}

export function makeServerStartup(overrides: Partial<ServerStartup> = {}): ServerStartup {
  return {
    image_label: "Java 21",
    custom_image: false,
    images: [{ label: "Java 21" }, { label: "Java 17" }],
    startup_label: "Default",
    startup_argv: ["java", "-jar", "{{env.SERVER_JARFILE}}", "nogui"],
    variables: [
      makeStartupVariable(),
      makeStartupVariable({
        env_name: "SERVER_JARFILE",
        name: "Server jar file",
        description: "",
        value: "server.jar",
        user_access: "read",
      }),
      makeStartupVariable({
        env_name: "EULA",
        name: "Accept EULA",
        description: "You accept the Minecraft EULA.",
        value: "0",
        rules: {
          type: "boolean",
          required: true,
          min_length: null,
          max_length: null,
          patterns: [],
          minimum: null,
          maximum: null,
          true_value: "1",
          false_value: "0",
          values: [],
        },
      }),
    ],
    ...overrides,
  };
}

export function makeAdminServerListItem(
  overrides: Partial<AdminServerListItem> = {},
): AdminServerListItem {
  return {
    id: "srv_01jd0000000000000000000001",
    name: "Lobby",
    node_id: "node_01jd0000000000000000000001",
    owner_id: "usr_01jd0000000000000000000001",
    external_id: null,
    primary_allocation: null,
    runtime_state: "offline",
    suspended: false,
    deletion_state: null,
    ...overrides,
  };
}

export function makeDirectoryUser(overrides: Partial<UserDirectoryEntry> = {}): UserDirectoryEntry {
  return {
    id: "usr_01jd0000000000000000000002",
    username: "player",
    email: "player@example.com",
    root_admin: false,
    setup_pending: false,
    created_at: "2026-11-23T09:00:00Z",
    ...overrides,
  };
}
