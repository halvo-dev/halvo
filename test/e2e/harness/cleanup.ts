// TASK-0264: the deterministic suite (`task e2e`, `task e2e:tier`) deletes
// the servers a project no longer needs, so its specs fit a 6 GiB node.
//
// The panel admits server memory up to node RAM × (1 + overallocation) −
// reserve, stopped servers included (SPEC-0004). On the 6 GiB halvo-root VM
// that is about 4.8 GiB at the node's defaults, which the suite's servers
// together exceed; deleting them per project keeps every spec within the
// defaults, which the harness must not change.
//
// The sweep runs in the teardown of a worker-scoped fixture
// (harness/fixtures.ts): after the project's last test, and after every
// failed test, since Playwright replaces the worker then. It deletes every
// server on the node except the ones the spec file hands to a later project
// (`test.use({ keepServers: [...] })`, documented in that spec), waits until
// the panel has forgotten each one (the daemon confirmed the deletion and
// the memory is released), and then fails the run if more than
// MAX_LEFTOVER_SERVERS servers remain.

import type { APIRequestContext } from "@playwright/test";
import type { RunState } from "./run-state.ts";

/**
 * Servers that may remain on the node after a project's sweep. Two is the
 * largest hand-off of the suite: core-subusers leaves e2e-core-network (for
 * core-pages and core-network-restart) and e2e-core-subusers (for
 * core-pages), 2 × 256 MiB of the ≈ 4.8 GiB budget; the largest single
 * project (resources-update) needs at most 1.4 GiB besides its
 * overallocation probe, which sizes itself to what is free. The check
 * counts every remaining server, stopped or running, so it is stricter
 * than a count of stopped ones.
 */
export const MAX_LEFTOVER_SERVERS = 2;

/** How long one deletion may take until the panel answers 404 (core-lifecycle's bound). */
const DELETE_TIMEOUT_MS = 180_000;

export interface ListedServer {
  id: string;
  name: string;
  runtime_state?: string;
  deletion_state?: string | null;
}

/** The deterministic chain (not a focused suite): the suites `e2e` and `e2e-tiers` run. */
export function sweepsServers(state: RunState): boolean {
  return (
    state.suite === "deterministic" &&
    !state.backupsEnabled &&
    !state.backupsOnly &&
    !state.schedDb &&
    !state.activity &&
    !state.auth &&
    !state.adminSuite &&
    !state.transfers &&
    !state.network &&
    !state.parity
  );
}

/** The servers a sweep deletes: every one whose name the project does not hand on. */
export function toDelete(
  servers: readonly ListedServer[],
  keep: readonly string[],
): ListedServer[] {
  const kept = new Set(keep);
  return servers.filter((s) => !kept.has(s.name));
}

/** Why the node holds too many servers after a sweep, or null. */
export function leftoverProblem(
  remaining: readonly ListedServer[],
  max = MAX_LEFTOVER_SERVERS,
): string | null {
  if (remaining.length <= max) return null;
  const list = remaining.map((s) => `${s.name} (${s.runtime_state ?? "?"})`).join(", ");
  return `${remaining.length} servers remain on the node after the project, at most ${max} allowed: ${list}`;
}

/** Every server the admin sees, across pages. */
export async function listAllServers(request: APIRequestContext): Promise<ListedServer[]> {
  const servers: ListedServer[] = [];
  let cursor: string | null = null;
  do {
    const query: string =
      cursor === null ? "?limit=100" : `?limit=100&cursor=${encodeURIComponent(cursor)}`;
    const res = await request.get(`/api/application/servers${query}`);
    if (res.status() !== 200) {
      throw new Error(`server sweep: GET /api/application/servers answered ${res.status()}`);
    }
    const page = (await res.json()) as { data: ListedServer[]; next_cursor: string | null };
    servers.push(...page.data);
    cursor = page.next_cursor;
  } while (cursor !== null);
  return servers;
}

/**
 * Deletes every server not named in `keep` and waits until the panel answers
 * 404 for each; returns the servers left on the node.
 */
export async function sweepServers(
  request: APIRequestContext,
  state: Pick<RunState, "panelURL">,
  keep: readonly string[],
): Promise<ListedServer[]> {
  const doomed = toDelete(await listAllServers(request), keep);
  const errors: string[] = [];
  for (const s of doomed) {
    const res = await request.delete(`/api/application/servers/${s.id}`, {
      headers: { Origin: state.panelURL },
    });
    // 404: already gone (a deletion of the spec itself finished meanwhile).
    if (res.status() !== 202 && res.status() !== 404) {
      const code = ((await res.json().catch(() => ({}))) as { code?: string }).code;
      errors.push(`DELETE ${s.name}: ${res.status()} ${code ?? "no code"}`);
    }
  }
  for (const s of doomed) {
    const deadline = Date.now() + DELETE_TIMEOUT_MS;
    let status = 0;
    for (;;) {
      status = (await request.get(`/api/application/servers/${s.id}`)).status();
      if (status === 404 || Date.now() > deadline) break;
      await new Promise((r) => setTimeout(r, 1000));
    }
    if (status !== 404) {
      const after = `${DELETE_TIMEOUT_MS / 1000} s`;
      errors.push(`${s.name}: still known to the panel after ${after} (${status})`);
    }
  }
  if (errors.length > 0) {
    throw new Error(`server sweep failed:\n  ${errors.join("\n  ")}`);
  }
  return listAllServers(request);
}
