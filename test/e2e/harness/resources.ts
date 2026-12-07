// SPEC-0004 helpers of the resource flows (TASK-0036): the `runtime: jvm`
// test egg, API views of servers and nodes, and the console's argv line.
//
// The JVM test egg is derived from the native test-server egg
// (test/eggs/halvo-test-server.egg.json, owned by TASK-0018) at run time:
// test/eggs is not part of this task, and SPEC-0004 AC-41 asks for the test
// server image with `runtime: jvm` and `java_major` 21. The test server
// ignores the JVM flags in its argv and prints them on `argv`, which is
// what AC-41 compares against the effective command line.

import { expect, type Page } from "@playwright/test";
import { readEggFixture } from "./eggs.ts";
import { openDiagnostics } from "./ui.ts";

export const JVM_JAVA_MAJOR = 21;

/** Hidden variables of the JVM egg; their values reach the startup argv (S-13, AC-21). */
export const HIDDEN_LONG_VAR = "HALVO_E2E_RES_HIDDEN";
export const HIDDEN_ONE_VAR = "HALVO_E2E_RES_ONE";

/** One-byte hidden values: characters the egg JSON never contains (as eggs-flow.spec.ts). */
export const ONE_BYTE_CHOICES = ["~", "`"];

interface EggVariable {
  env_name: string;
  name: string;
  description: string;
  default: string;
  user_access: "hidden" | "read" | "write";
  rules: {
    type: "string";
    required: boolean;
    min_length: number | null;
    max_length: number | null;
    patterns: string[];
    minimum: null;
    maximum: null;
    true_value: null;
    false_value: null;
    values: string[];
  };
}

const hiddenString = (env: string, name: string, max: number): EggVariable => ({
  env_name: env,
  name,
  description: "Hidden; generated per run, must be redacted everywhere (SPEC-0004 AC-21, S-13).",
  default: "",
  user_access: "hidden",
  rules: {
    type: "string",
    required: false,
    min_length: null,
    max_length: max,
    patterns: [],
    minimum: null,
    maximum: null,
    true_value: null,
    false_value: null,
    values: [],
  },
});

/**
 * The `halvo.egg/v1` JVM test egg: the native test-server egg with
 * `runtime: jvm`, `java_major` 21 on its image, the `{{JVM_OPTS}}` splice as
 * argv[1] (SPEC-0004 D20: one whole element at index ≥ 1, preceded only by
 * options) and two hidden variables placed after it.
 */
export function jvmTestEgg(name: string): Record<string, unknown> {
  const egg = JSON.parse(readEggFixture("halvo-test-server.egg.json")) as Record<string, unknown>;
  const images = egg.images as Array<Record<string, unknown>>;
  const startup = egg.startup as Array<{ label: string; argv: string[] }>;
  return {
    ...egg,
    name,
    description:
      "JVM test egg of the SPEC-0004 E2E flows, derived from the native test-server egg.",
    runtime: "jvm",
    images: images.map((image) => ({ ...image, java_major: JVM_JAVA_MAJOR })),
    startup: startup.map((s) => ({
      ...s,
      argv: [
        ...s.argv.slice(0, 1),
        "{{JVM_OPTS}}",
        `${HIDDEN_LONG_VAR}={{var.${HIDDEN_LONG_VAR}}}`,
        `${HIDDEN_ONE_VAR}={{var.${HIDDEN_ONE_VAR}}}`,
      ],
    })),
    variables: [
      hiddenString(HIDDEN_LONG_VAR, "Hidden long value", 64),
      hiddenString(HIDDEN_ONE_VAR, "Hidden one-byte value", 1),
    ],
  };
}

/** The heap flags the planner emits for a heap (SPEC-0004 § Behavior 9, D21). */
export const heapFlags = (heapMiB: number): string[] => [`-Xms${heapMiB}M`, `-Xmx${heapMiB}M`];

/** The argv the test server prints for `argv` (`argv: ["/halvo-test-server",…]`). */
export function parseArgvLine(text: string): string[] | null {
  const m = /argv: (\[.*\])\s*$/m.exec(text);
  if (m?.[1] === undefined) {
    return null;
  }
  const parsed: unknown = JSON.parse(m[1]);
  return Array.isArray(parsed) && parsed.every((a) => typeof a === "string") ? parsed : null;
}

/** The fields of the client Server view the resource flows read (contracts/openapi/panel.yaml). */
export interface ResourceServer {
  id: string;
  runtime_state: string;
  generation?: number;
  limits: {
    memory_mib: number;
    cpu_percent: number;
    disk_mib: number;
    unlimited?: { disk: boolean; cpu: boolean };
  };
  heap_mib?: number;
  last_command?: { action: string; status: string; error_type: string | null } | null;
  restart_required?: boolean;
  restart_required_fields?: string[];
  pending_resource_update?: { state: string; error_type: string | null } | null;
  applied_resources?: { memory_mib?: number; cpu_percent?: number; disk_mib?: number } | null;
  bridge_address?: string | null;
  last_exit?: { reason: string; exit_code: number | null } | null;
  /** SPEC-0014 D7: running with a spec generation the node has not applied yet. */
  config_pending_restart?: boolean;
  /** SPEC-0014 D1, D37, D63 (TASK-0132): the last crash and the restart decision. */
  crash_locked?: boolean;
  last_crash?: {
    at: string;
    exit_code: number;
    oom: boolean;
    decision: "restarted" | "crash_locked" | "policy_disabled";
  } | null;
  effective_startup?: {
    argv: string[];
    argv_truncated: boolean;
    jvm: { profile: string | null; heap_mib: number; active_processor_count: number } | null;
  } | null;
  resources?: {
    sampled_at: string;
    disk_state: string;
    disk_used_bytes: number | null;
    oom_kills: number;
  } | null;
}

export interface ResourceNode {
  id: string;
  disk_quota_mode?: string | null;
  cpu_cores?: Array<{ index: number; logical_cpus: number[]; server_id?: string | null }> | null;
  settings?: {
    disk_overallocation_percent: number;
    memory_overallocation_percent: number;
    reserved_shared_cores: number;
    memory_reserve_mib: number;
  };
  allocation?: {
    memory_allocated_mib: number;
    memory_allowed_mib: number | null;
    memory_total_mib: number | null;
    over_allowed: boolean;
  } | null;
}

export async function clientServer(page: Page, id: string): Promise<ResourceServer> {
  const res = await page.request.get(`/api/client/servers/${id}`);
  expect(res.status(), `GET server ${id}`).toBe(200);
  return (await res.json()) as ResourceServer;
}

/**
 * The physical cores a new server could dedicate, the SPA's rule (AC-36):
 * cores no server holds, minus the ones reserved for shared servers. A
 * one-core host (a 2-vCPU CI runner) has none: the reserve is at least 1.
 */
export function dedicatableCores(node: ResourceNode): number {
  const free = (node.cpu_cores ?? []).filter((core) => (core.server_id ?? null) === null).length;
  return Math.max(0, free - (node.settings?.reserved_shared_cores ?? 1));
}

export async function adminNode(page: Page, id: string): Promise<ResourceNode> {
  const res = await page.request.get(`/api/application/nodes/${id}`);
  expect(res.status(), `GET node ${id}`).toBe(200);
  return (await res.json()) as ResourceNode;
}

/** Polls the client view of a server until `done` holds; returns that view. */
export async function waitForServer(
  page: Page,
  id: string,
  what: string,
  done: (s: ResourceServer) => boolean,
  timeoutMs: number,
): Promise<ResourceServer> {
  let last: ResourceServer | undefined;
  await expect
    .poll(
      async () => {
        last = await clientServer(page, id);
        return done(last);
      },
      { message: `server ${id}: ${what}`, timeout: timeoutMs, intervals: [500, 1000, 2000] },
    )
    .toBe(true);
  return last as ResourceServer;
}

/** The ID of an egg by name (GET /api/application/eggs, first page of 100). */
export async function eggIdByName(page: Page, name: string): Promise<string> {
  const res = await page.request.get("/api/application/eggs?limit=100");
  expect(res.status(), "GET eggs").toBe(200);
  const body = (await res.json()) as { data: Array<{ id: string; name: string }> };
  const found = body.data.find((e) => e.name === name);
  if (found === undefined) {
    throw new Error(`egg ${JSON.stringify(name)} is missing from the first page of eggs`);
  }
  return found.id;
}

/** PATCH /api/application/servers/{id}/resources (SPEC-0004 D41); status, code and body. */
export async function patchResources(
  page: Page,
  panelURL: string,
  id: string,
  body: Record<string, unknown>,
): Promise<{ status: number; code?: string; commandId?: string }> {
  const res = await page.request.patch(`/api/application/servers/${id}/resources`, {
    headers: { Origin: panelURL },
    data: body,
  });
  const json = (await res.json().catch(() => ({}))) as { code?: string; command_id?: string };
  return { status: res.status(), code: json.code, commandId: json.command_id };
}

/** PATCH /api/application/nodes/{id} (SPEC-0004 D42, node settings). */
export async function patchNodeSettings(
  page: Page,
  panelURL: string,
  id: string,
  body: Record<string, number | null>,
): Promise<{ status: number; code?: string }> {
  const res = await page.request.patch(`/api/application/nodes/${id}`, {
    headers: { Origin: panelURL },
    data: {
      disk_overallocation_percent: null,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
      ...body,
    },
  });
  const json = (await res.json().catch(() => ({}))) as { code?: string };
  return { status: res.status(), code: json.code };
}

/**
 * Collects the console lines the page receives over its console WebSockets
 * (`{"type":"output","lines":[…]}`, web/ws-types). The terminal soft-wraps a
 * long line over several rows, so a line is read from the frames, whole.
 * Attach before the page opens the console.
 */
export function collectConsoleLines(page: Page): () => string[] {
  const lines: string[] = [];
  page.on("websocket", (ws) => {
    ws.on("framereceived", ({ payload }) => {
      if (typeof payload !== "string") {
        return;
      }
      try {
        const msg = JSON.parse(payload) as { type?: string; lines?: unknown };
        if (msg.type === "output" && Array.isArray(msg.lines)) {
          for (const l of msg.lines) {
            if (typeof l === "string") {
              lines.push(l);
            }
          }
        }
      } catch {
        // Not a JSON frame of the console protocol.
      }
    });
  });
  return () => [...lines];
}

/**
 * Node memory overallocation (percent) of the online suite (SPEC-0004 D42):
 * the panel admits memory for every server, stopped ones included, and the
 * Minecraft servers of the suite run one at a time.
 */
export const ONLINE_MEMORY_OVERALLOCATION = 200;

/**
 * Resource report pacing (SPEC-0004 § 12, D15). The daemon sends one report
 * every 30 s (internal/daemon/link ReportInterval) and the server page of a
 * running server refetches every 30 s (web/app RESOURCE_REFRESH_MS). The two
 * are not in phase, so a state reaches the page up to about a minute after it
 * arose, more on a loaded host; one report interval is not a safe wait.
 */
export const DAEMON_REPORT_MS = 30_000;
export const PAGE_REFRESH_MS = 30_000;
/** Wait for the panel's view: the report in flight, the next one, and margin. */
export const REPORT_WAIT_MS = 2 * DAEMON_REPORT_MS + 30_000;
/** Wait for the page once the panel has the state: one refetch and margin. */
export const PAGE_WAIT_MS = PAGE_REFRESH_MS + 15_000;
/** Console results of the test server's disk commands on a loaded host. */
export const CONSOLE_RESULT_MS = 240_000;

/**
 * Waits for a disk state in the panel's API view first (no page refetch
 * phase involved), then on the server page (one refetch), in its opened
 * "Diagnostics" disclosure.
 */
export async function expectDiskState(
  page: Page,
  id: string,
  state: "ok" | "warning" | "exceeded",
  panelTimeoutMs = REPORT_WAIT_MS,
): Promise<void> {
  await waitForServer(
    page,
    id,
    `disk_state ${state}`,
    (s) => s.resources?.disk_state === state,
    panelTimeoutMs,
  );
  // The disk state pill sits in the server page's "Diagnostics" (TASK-0292).
  await openDiagnostics(page);
  await expect(page.locator(`[data-disk-state="${state}"]`)).toBeVisible({
    timeout: PAGE_WAIT_MS,
  });
}
