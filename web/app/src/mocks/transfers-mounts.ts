// The SPEC-0011 part of the MSW-backed preview (TASK-0109): server transfers
// with their state machine, batches and mounts. Typed from the generated client
// like panel.ts; behavior follows SPEC-0011 closely enough to drive the UI, not
// to replace the panel's own tests. A started transfer advances one state per
// read (the UI polls); the seeded ones of the `transfers` scenario stay where
// they are until canceled or reverted, so every state can be looked at.
import type { HttpHandler } from "msw";
import { pathProblem } from "@/features/mounts/mount-model";
import { isTerminal } from "@/features/transfers/transfer-model";
import type { Schemas, Server } from "@/lib/api";
import { type CoreOpsContext, grantsOf } from "@/mocks/core-ops";
import { makeAllocation, PAPER_EGG_ID } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";

type Transfer = Schemas["Transfer"];
type TransferState = Schemas["TransferState"];
type Mount = Schemas["Mount"];
type ServerMount = Schemas["ServerMount"];

interface MockBatch {
  id: string;
  target_node_id: string;
  requested_by: string | null;
  created_at: string;
}

export interface TransferMountMockState {
  transfers: Transfer[];
  /** Transfer IDs that do not advance on reads (the seeded states). */
  frozen: string[];
  batches: MockBatch[];
  mounts: Mount[];
  /** Enabled mount IDs per server. */
  serverMounts: Record<string, string[]>;
  /** Mounts that the last start left out, by server and mount (TASK-0677). */
  skippedMounts?: Record<string, Record<string, NonNullable<ServerMount["skipped_reason"]>>>;
}

const NODE_1 = "node_01jd0000000000000000000001";
const NODE_2 = "node_01jd0000000000000000000002";
export const TRANSFER_NODE_3 = "node_01jd0000000000000000000003";
const LOBBY = "srv_01jd0000000000000000000001";
const SURVIVAL = "srv_01jd0000000000000000000002";
const CREATIVE = "srv_01jd0000000000000000000003";
export const MINIGAMES = "srv_01jd0000000000000000000004";
const BATCH = "tfb_01jd0000000000000000000001";
const ADMIN = "usr_01jd0000000000000000000001";
const MOUNT_MAPS = "mnt_01jd0000000000000000000001";
const MOUNT_PLUGINS = "mnt_01jd0000000000000000000002";
const MOUNT_ARCHIVE = "mnt_01jd0000000000000000000003";
const GIB = 1024 ** 3;

function makeTransfer(overrides: Partial<Transfer>): Transfer {
  return {
    id: "trf_01jd0000000000000000000001",
    server_id: LOBBY,
    source_node_id: NODE_1,
    target_node_id: TRANSFER_NODE_3,
    state: "pending",
    phase: null,
    attempt: 0,
    error_code: null,
    bytes_total: 0,
    bytes_done: 0,
    skipped_special_files: 0,
    skipped_symlinks: 0,
    take_node_local_repository: false,
    start_on_completion: false,
    batch_id: null,
    requested_by: ADMIN,
    created_at: "2026-11-25T08:00:00Z",
    started_at: null,
    finished_at: null,
    ...overrides,
  };
}

/** Free allocations of node-3, the online target of the `transfers` scenario. */
export function transferTargetAllocations() {
  return [25565, 25566, 25567, 25568, 25569].map((port, index) =>
    makeAllocation({
      id: `alloc_01jd${String(20 + index).padStart(22, "0")}`,
      node_id: TRANSFER_NODE_3,
      ip: "198.51.100.7",
      port,
      alias: null,
    }),
  );
}

export function initialTransfersMounts(seed: boolean): TransferMountMockState {
  if (!seed) return { transfers: [], frozen: [], batches: [], mounts: [], serverMounts: {} };
  const transfers: Transfer[] = [
    // Lobby came from node-2 once; the transfer ended.
    makeTransfer({
      id: "trf_01jd0000000000000000000001",
      server_id: LOBBY,
      source_node_id: NODE_2,
      target_node_id: NODE_1,
      state: "done",
      phase: "published",
      attempt: 1,
      bytes_total: 3 * GIB,
      bytes_done: 3 * GIB,
      take_node_local_repository: true,
      start_on_completion: true,
      created_at: "2026-11-20T08:00:00Z",
      started_at: "2026-11-20T08:00:05Z",
      finished_at: "2026-11-20T08:09:40Z",
    }),
    // Survival: the commit failed on node-3 (revert).
    makeTransfer({
      id: "trf_01jd0000000000000000000002",
      server_id: SURVIVAL,
      state: "commit_failed",
      phase: "publishing",
      attempt: 1,
      error_code: "node_offline",
      bytes_total: 10 * GIB,
      bytes_done: 10 * GIB,
      skipped_symlinks: 3,
      created_at: "2026-11-25T07:00:00Z",
      started_at: "2026-11-25T07:00:04Z",
    }),
    // Creative and Minigames move in one batch: one is committing, one streams.
    makeTransfer({
      id: "trf_01jd0000000000000000000003",
      server_id: CREATIVE,
      state: "committing",
      phase: "publishing",
      attempt: 1,
      bytes_total: 2 * GIB,
      bytes_done: 2 * GIB,
      batch_id: BATCH,
      created_at: "2026-11-25T09:00:00Z",
      started_at: "2026-11-25T09:00:03Z",
    }),
    makeTransfer({
      id: "trf_01jd0000000000000000000004",
      server_id: MINIGAMES,
      state: "streaming",
      phase: "streaming",
      attempt: 2,
      error_code: "transfer_verification_failed",
      bytes_total: 6 * GIB,
      bytes_done: Math.round(2.2 * GIB),
      skipped_special_files: 2,
      take_node_local_repository: true,
      batch_id: BATCH,
      created_at: "2026-11-25T09:00:00Z",
      started_at: "2026-11-25T09:00:03Z",
    }),
  ];
  return {
    transfers,
    frozen: transfers.map((transfer) => transfer.id),
    batches: [
      {
        id: BATCH,
        target_node_id: TRANSFER_NODE_3,
        requested_by: ADMIN,
        created_at: "2026-11-25T09:00:00Z",
      },
    ],
    mounts: [
      {
        id: MOUNT_MAPS,
        name: "Gemeinsame-Weltkarten-für-alle-Lobbyserver-des-Netzwerks",
        description:
          "Schreibgeschützte Weltkarten, die alle Lobbyserver gemeinsam nutzen und die das Team zentral pflegt.",
        source_path: "/srv/halvo/mounts/weltkarten-für-alle-lobbyserver-des-gesamten-netzwerks",
        target_path: "/mnt/weltkarten",
        read_only: true,
        user_mountable: true,
        node_ids: [],
        egg_ids: [],
        created_at: "2026-11-21T10:00:00Z",
      },
      {
        id: MOUNT_PLUGINS,
        name: "Plugins",
        description: "",
        source_path: "/srv/halvo/mounts/plugins",
        target_path: "/mnt/plugins",
        read_only: false,
        user_mountable: false,
        node_ids: [NODE_1],
        egg_ids: [],
        created_at: "2026-11-21T10:05:00Z",
      },
      {
        id: MOUNT_ARCHIVE,
        name: "Kartenarchiv",
        description: "Ältere Karten für den Proxy.",
        source_path: "/srv/halvo/mounts/Größe/Übersicht",
        target_path: "/mnt/archiv",
        read_only: true,
        user_mountable: true,
        node_ids: [],
        egg_ids: ["egg_01jd0000000000000000000003"],
        created_at: "2026-11-21T10:10:00Z",
      },
    ],
    serverMounts: { [LOBBY]: [MOUNT_PLUGINS], [SURVIVAL]: [MOUNT_MAPS] },
    skippedMounts: {
      [LOBBY]: { [MOUNT_PLUGINS]: "mount_shares_filesystem" },
      [SURVIVAL]: { [MOUNT_MAPS]: "mount_invalid" },
    },
  };
}

const PHASE: Partial<Record<TransferState, Transfer["phase"]>> = {
  claimed: "claimed",
  source_stopped: "source_stopped",
  streaming: "streaming",
  verified: "verified",
  committing: "publishing",
  committed: "published",
};

export function createTransferMountHandlers(
  ctx: CoreOpsContext,
  state: () => TransferMountMockState,
): HttpHandler[] {
  const admin = () => ctx.signedIn() && ctx.user().root_admin;
  const deny = () => (ctx.signedIn() ? problem("forbidden") : problem("unauthorized"));
  const server = (id: string) => ctx.servers().find((candidate) => candidate.id === id);
  const active = (serverId: string) =>
    state().transfers.find((t) => t.server_id === serverId && !isTerminal(t.state));
  const latest = (serverId: string) =>
    active(serverId) ??
    state()
      .transfers.filter((t) => t.server_id === serverId)
      .sort((a, b) => b.created_at.localeCompare(a.created_at))[0];

  function finish(transfer: Transfer, next: TransferState) {
    transfer.state = next;
    transfer.finished_at = ctx.now();
    const moved = server(transfer.server_id);
    if (moved === undefined) return;
    moved.transferring = false;
    if (next === "done") {
      moved.node_id = transfer.target_node_id;
      if (transfer.start_on_completion) moved.runtime_state = "running";
    }
  }

  /** One step of a transfer that is not frozen. */
  function advance(transfer: Transfer) {
    if (isTerminal(transfer.state) || state().frozen.includes(transfer.id)) return;
    const moved = server(transfer.server_id);
    switch (transfer.state) {
      case "pending":
        transfer.state = "claimed";
        transfer.attempt = 1;
        transfer.started_at = ctx.now();
        break;
      case "claimed":
        transfer.state = "source_stopped";
        transfer.bytes_total = 4 * GIB;
        if (moved !== undefined) moved.runtime_state = "offline";
        break;
      case "source_stopped":
        transfer.state = "streaming";
        transfer.bytes_done = GIB;
        break;
      case "streaming":
        transfer.bytes_done = Math.min(transfer.bytes_total, transfer.bytes_done + 1.5 * GIB);
        if (transfer.bytes_done >= transfer.bytes_total) transfer.state = "verified";
        break;
      case "verified":
        transfer.state = "committing";
        break;
      case "committing":
        transfer.state = "committed";
        break;
      case "committed":
        transfer.state = "source_cleaned";
        break;
      case "source_cleaned":
        finish(transfer, "done");
        break;
      case "canceling":
        finish(transfer, "canceled");
        break;
      case "reverting":
        finish(transfer, "reverted");
        break;
      default:
        break;
    }
    transfer.phase = PHASE[transfer.state] ?? transfer.phase;
  }

  function advanceAll() {
    for (const transfer of state().transfers) advance(transfer);
    ctx.save();
  }

  function unfreeze(transfer: Transfer) {
    const frozen = state().frozen;
    const index = frozen.indexOf(transfer.id);
    if (index !== -1) frozen.splice(index, 1);
  }

  /** A start check of startServerTransfer for one server (shared with batches). */
  function startProblem(subject: Server, targetId: string) {
    const target = ctx.nodes().find((node) => node.id === targetId);
    if (target === undefined || target.id === subject.node_id) {
      return problem("validation_failed", {
        errors: [{ pointer: "/target_node_id", code: "validation_failed" }],
      });
    }
    if (target.status !== "online") return problem("transfer_target_unavailable");
    // "busy" in the name: a backup or restore of the server is running (D26).
    if (subject.name.toLowerCase().includes("busy")) return problem("server_busy");
    return undefined;
  }

  /**
   * TASK-0654: Survival has backups in two node-local targets, and a transfer
   * can take only one along. Only the detail names the server.
   */
  function repositoryProblem(subject: Server, take: boolean) {
    if (!take || subject.id !== SURVIVAL) return undefined;
    return problem("validation_failed", {
      errors: [{ pointer: "/take_node_local_repository", code: "validation_failed" }],
      detail: `Server ${subject.id} has backups in more than one node-local backup target, and a transfer can take only one along.`,
    });
  }

  function create(subject: Server, overrides: Partial<Transfer>): Transfer {
    const transfer = makeTransfer({
      id: ctx.nextId("trf"),
      server_id: subject.id,
      source_node_id: subject.node_id,
      requested_by: ctx.user().id,
      created_at: ctx.now(),
      ...overrides,
    });
    state().transfers.push(transfer);
    subject.transferring = true;
    return transfer;
  }

  function batchBody(batch: MockBatch) {
    const transfers = state().transfers.filter((t) => t.batch_id === batch.id);
    const count = (states: TransferState[]) =>
      transfers.filter((t) => states.includes(t.state)).length;
    return {
      ...batch,
      summary: {
        total: transfers.length,
        pending: count(["pending"]),
        active: transfers.filter((t) => !isTerminal(t.state) && t.state !== "pending").length,
        done: count(["done"]),
        failed: count(["failed"]),
        canceled: count(["canceled"]),
        reverted: count(["reverted"]),
      },
      transfers: transfers.map((t) => ({
        server_id: t.server_id,
        transfer_id: t.id,
        state: t.state,
        error_code: t.error_code,
      })),
    };
  }

  const cancelable: TransferState[] = [
    "pending",
    "claimed",
    "source_stopped",
    "streaming",
    "verified",
  ];

  // --- Mounts ---
  const fits = (mount: Mount, subject: Server) =>
    (mount.node_ids.length === 0 || mount.node_ids.includes(subject.node_id)) &&
    (mount.egg_ids.length === 0 ||
      (subject.egg_id !== undefined && mount.egg_ids.includes(subject.egg_id)));
  const enabledOf = (serverId: string) => state().serverMounts[serverId] ?? [];
  const asServerMount = (mount: Mount, serverId: string): ServerMount => {
    const enabled = enabledOf(serverId).includes(mount.id);
    const skipped = enabled ? state().skippedMounts?.[serverId]?.[mount.id] : undefined;
    return {
      mount_id: mount.id,
      name: mount.name,
      description: mount.description,
      target_path: mount.target_path,
      read_only: mount.read_only,
      user_mountable: mount.user_mountable,
      enabled,
      ...(skipped !== undefined && { skipped_reason: skipped }),
    };
  };
  const byName = (a: Mount, b: Mount) => a.name.localeCompare(b.name);
  const overlaps = (paths: string[]) =>
    paths.some((a, i) =>
      paths.some((b, j) => i !== j && (a === b || a.startsWith(`${b}/`) || b.startsWith(`${a}/`))),
    );
  function markChanged(subject: Server) {
    if (subject.runtime_state === "running" || subject.runtime_state === "starting") {
      subject.config_pending_restart = true;
    }
  }
  function mountProblem(body: {
    sourcePath?: string | undefined;
    targetPath?: string | undefined;
  }) {
    const errors: { pointer: string; code: string }[] = [];
    if (body.sourcePath !== undefined && pathProblem(body.sourcePath, "source") !== undefined) {
      errors.push({ pointer: "/source_path", code: "mount_invalid" });
    }
    if (body.targetPath !== undefined && pathProblem(body.targetPath, "target") !== undefined) {
      errors.push({ pointer: "/target_path", code: "mount_invalid" });
    }
    return errors.length > 0 ? problem("mount_invalid", { errors }) : undefined;
  }

  return [
    onGet("/api/application/servers/{server_id}/transfer", ({ params }) => {
      if (!admin()) return deny();
      advanceAll();
      const found = latest(params.server_id);
      return found === undefined ? problem("not_found") : json(found);
    }),
    onPost("/api/application/servers/{server_id}/transfer", async ({ params, request }) => {
      if (!admin()) return deny();
      const subject = server(params.server_id);
      if (subject === undefined) return problem("not_found");
      if (active(subject.id) !== undefined) return problem("server_transferring");
      const body = await request.json();
      const refused =
        startProblem(subject, body.target_node_id) ??
        repositoryProblem(subject, body.take_node_local_repository === true);
      if (refused !== undefined) return refused;
      if ("primary_id" in body.allocations) {
        const ids = [body.allocations.primary_id, ...body.allocations.additional_ids];
        const free = ctx
          .core()
          .allocations.filter((a) => a.node_id === body.target_node_id && a.server_id === null);
        if (ids.some((id) => !free.some((a) => a.id === id))) return problem("allocation_in_use");
      }
      const transfer = create(subject, {
        target_node_id: body.target_node_id,
        take_node_local_repository: body.take_node_local_repository ?? false,
        start_on_completion: body.start_on_completion ?? false,
      });
      ctx.save();
      return json(transfer, 202);
    }),
    onPost("/api/application/servers/{server_id}/transfer/cancel", ({ params }) => {
      if (!admin()) return deny();
      const transfer = active(params.server_id);
      if (transfer === undefined) return problem("not_found");
      if (transfer.state === "canceling") return json(transfer, 202);
      if (!cancelable.includes(transfer.state)) return problem("transfer_committing");
      unfreeze(transfer);
      transfer.state = "canceling";
      ctx.save();
      return json(transfer, 202);
    }),
    onPost("/api/application/servers/{server_id}/transfer/revert", ({ params }) => {
      if (!admin()) return deny();
      const transfer = active(params.server_id);
      if (transfer === undefined) return problem("not_found");
      if (transfer.state === "reverting") return json(transfer, 202);
      if (transfer.state !== "commit_failed") return problem("conflict");
      unfreeze(transfer);
      transfer.state = "reverting";
      ctx.save();
      return json(transfer, 202);
    }),
    onGet("/api/application/transfers", ({ request }) => {
      if (!admin()) return deny();
      advanceAll();
      const query = new URL(request.url).searchParams;
      const wanted = query.get("state");
      const serverId = query.get("server_id");
      const nodeId = query.get("node_id");
      const batchId = query.get("batch_id");
      const data = state()
        .transfers.filter(
          (t) =>
            (wanted === null ||
              (wanted === "active" ? !isTerminal(t.state) : t.state === wanted)) &&
            (serverId === null || t.server_id === serverId) &&
            (nodeId === null || t.source_node_id === nodeId || t.target_node_id === nodeId) &&
            (batchId === null || t.batch_id === batchId),
        )
        .sort((a, b) => b.created_at.localeCompare(a.created_at));
      return json({ data, next_cursor: null });
    }),
    onPost("/api/application/transfers/batch", async ({ request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      const subjects = body.server_ids.map((id) => server(id));
      if (subjects.some((subject) => subject === undefined)) return problem("not_found");
      for (const [index, subject] of subjects.entries()) {
        if (subject === undefined) continue;
        const repositories = repositoryProblem(subject, body.take_node_local_repository === true);
        if (repositories !== undefined) return repositories;
        // The whole batch is refused with that server's problem, pointing at it (D12).
        const at = [{ pointer: `/server_ids/${index}`, code: "transfer_exists" }];
        if (active(subject.id) !== undefined) return problem("transfer_exists", { errors: at });
        if (subject.name.toLowerCase().includes("busy")) {
          return problem("server_busy", {
            errors: [{ pointer: `/server_ids/${index}`, code: "server_busy" }],
          });
        }
        if (subject.node_id === body.target_node_id) {
          return problem("validation_failed", {
            errors: [{ pointer: `/server_ids/${index}`, code: "validation_failed" }],
          });
        }
        const refused = startProblem(subject, body.target_node_id);
        if (refused !== undefined) return refused;
      }
      const batch: MockBatch = {
        id: ctx.nextId("tfb"),
        target_node_id: body.target_node_id,
        requested_by: ctx.user().id,
        created_at: ctx.now(),
      };
      state().batches.push(batch);
      for (const subject of subjects) {
        if (subject === undefined) continue;
        create(subject, {
          target_node_id: body.target_node_id,
          batch_id: batch.id,
          take_node_local_repository: body.take_node_local_repository ?? false,
          start_on_completion: body.start_on_completion ?? false,
        });
      }
      ctx.save();
      return json(batchBody(batch), 202);
    }),
    onGet("/api/application/transfers/batches/{batch_id}", ({ params }) => {
      if (!admin()) return deny();
      advanceAll();
      const batch = state().batches.find((candidate) => candidate.id === params.batch_id);
      return batch === undefined ? problem("not_found") : json(batchBody(batch));
    }),
    onPost("/api/application/transfers/batches/{batch_id}/cancel", ({ params }) => {
      if (!admin()) return deny();
      const batch = state().batches.find((candidate) => candidate.id === params.batch_id);
      if (batch === undefined) return problem("not_found");
      for (const transfer of state().transfers) {
        if (transfer.batch_id !== batch.id || !cancelable.includes(transfer.state)) continue;
        unfreeze(transfer);
        transfer.state = "canceling";
      }
      ctx.save();
      return json(batchBody(batch), 202);
    }),

    onGet("/api/application/mounts", () => {
      if (!admin()) return deny();
      return json({ data: state().mounts.toSorted(byName), next_cursor: null });
    }),
    onPost("/api/application/mounts", async ({ request }) => {
      if (!admin()) return deny();
      const body = await request.json();
      if (state().mounts.some((mount) => mount.name === body.name)) {
        return problem("conflict", { errors: [{ pointer: "/name", code: "conflict" }] });
      }
      const refused = mountProblem({ sourcePath: body.source_path, targetPath: body.target_path });
      if (refused !== undefined) return refused;
      const mount: Mount = {
        id: ctx.nextId("mnt"),
        name: body.name,
        description: body.description ?? "",
        source_path: body.source_path,
        target_path: body.target_path,
        read_only: body.read_only ?? true,
        user_mountable: body.user_mountable ?? false,
        node_ids: body.node_ids ?? [],
        egg_ids: body.egg_ids ?? [],
        created_at: ctx.now(),
      };
      state().mounts.push(mount);
      ctx.save();
      return json(mount, 201);
    }),
    onGet("/api/application/mounts/{mount_id}", ({ params }) => {
      if (!admin()) return deny();
      const mount = state().mounts.find((candidate) => candidate.id === params.mount_id);
      return mount === undefined ? problem("not_found") : json(mount);
    }),
    onPatch("/api/application/mounts/{mount_id}", async ({ params, request }) => {
      if (!admin()) return deny();
      const mount = state().mounts.find((candidate) => candidate.id === params.mount_id);
      if (mount === undefined) return problem("not_found");
      const body = await request.json();
      if (
        body.name !== undefined &&
        state().mounts.some((other) => other.id !== mount.id && other.name === body.name)
      ) {
        return problem("conflict", { errors: [{ pointer: "/name", code: "conflict" }] });
      }
      const refused = mountProblem({ sourcePath: body.source_path, targetPath: body.target_path });
      if (refused !== undefined) return refused;
      Object.assign(mount, body);
      // Narrowing removes the mount from servers it no longer fits (updateMount).
      for (const subject of ctx.servers()) {
        const enabled = enabledOf(subject.id);
        if (enabled.includes(mount.id) && !fits(mount, subject)) {
          state().serverMounts[subject.id] = enabled.filter((id) => id !== mount.id);
          markChanged(subject);
        }
      }
      ctx.save();
      return json(mount);
    }),
    onDelete("/api/application/mounts/{mount_id}", ({ params }) => {
      if (!admin()) return deny();
      const mounts = state().mounts;
      const index = mounts.findIndex((candidate) => candidate.id === params.mount_id);
      if (index === -1) return problem("not_found");
      const users = ctx.servers().filter((s) => enabledOf(s.id).includes(params.mount_id));
      if (users.some((subject) => active(subject.id) !== undefined)) {
        return problem("server_transferring");
      }
      mounts.splice(index, 1);
      for (const subject of users) {
        state().serverMounts[subject.id] = enabledOf(subject.id).filter(
          (id) => id !== params.mount_id,
        );
        markChanged(subject);
      }
      ctx.save();
      return new Response(null, { status: 204 });
    }),
    onGet("/api/application/servers/{server_id}/mounts", ({ params }) => {
      if (!admin()) return deny();
      const subject = server(params.server_id);
      if (subject === undefined) return problem("not_found");
      const data = state()
        .mounts.filter((mount) => fits(mount, subject))
        .sort(byName)
        .map((mount) => asServerMount(mount, subject.id));
      return json({ data });
    }),
    onPut("/api/application/servers/{server_id}/mounts", async ({ params, request }) => {
      if (!admin()) return deny();
      const subject = server(params.server_id);
      if (subject === undefined) return problem("not_found");
      if (active(subject.id) !== undefined) return problem("server_transferring");
      const { mount_ids } = await request.json();
      const chosen = mount_ids.map((id) => state().mounts.find((mount) => mount.id === id));
      if (chosen.some((mount) => mount === undefined || !fits(mount, subject))) {
        return problem("mount_not_allowed");
      }
      if (overlaps(chosen.map((mount) => mount?.target_path ?? "")))
        return problem("mount_invalid");
      state().serverMounts[subject.id] = [...mount_ids];
      markChanged(subject);
      ctx.save();
      const data = state()
        .mounts.filter((mount) => fits(mount, subject))
        .sort(byName)
        .map((mount) => asServerMount(mount, subject.id));
      return json({ data });
    }),
    onGet("/api/client/servers/{server_id}/mounts", ({ params }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const subject = server(params.server_id);
      if (subject === undefined || grantsOf(ctx, subject).length === 0) {
        return problem("not_found");
      }
      const enabled = enabledOf(subject.id);
      const data = state()
        .mounts.filter(
          (mount) => enabled.includes(mount.id) || (mount.user_mountable && fits(mount, subject)),
        )
        .sort(byName)
        .map((mount) => asServerMount(mount, subject.id));
      return json({ data });
    }),
    onPut("/api/client/servers/{server_id}/mounts/{mount_id}", async ({ params, request }) => {
      if (!ctx.signedIn()) return problem("unauthorized");
      const subject = server(params.server_id);
      if (subject === undefined || grantsOf(ctx, subject).length === 0) {
        return problem("not_found");
      }
      if (!grantsOf(ctx, subject).includes("server.mounts.update")) return problem("forbidden");
      const mount = state().mounts.find((candidate) => candidate.id === params.mount_id);
      if (mount === undefined) return problem("not_found");
      if (!mount.user_mountable || !fits(mount, subject)) return problem("mount_not_allowed");
      if (active(subject.id) !== undefined) return problem("server_transferring");
      const { enabled } = await request.json();
      const current = enabledOf(subject.id).filter((id) => id !== mount.id);
      if (enabled) {
        const paths = [...current, mount.id].map(
          (id) => state().mounts.find((other) => other.id === id)?.target_path ?? "",
        );
        if (current.length >= 32 || overlaps(paths)) return problem("mount_invalid");
        current.push(mount.id);
      }
      state().serverMounts[subject.id] = current;
      markChanged(subject);
      ctx.save();
      return json(asServerMount(mount, subject.id));
    }),
  ];
}

/** The extra node and server of the `transfers` scenario (panel.ts adds them to the `servers` seed). */
export const TRANSFER_SCENARIO = {
  node: {
    id: TRANSFER_NODE_3,
    name: "Rechenzentrum-Helsinki-Süd-Ersatzknoten-03",
    public_url: "https://node-3.example.com:8443",
  },
  server: {
    id: MINIGAMES,
    name: "Minigames-Turnierwochenende-mit-Bestenliste",
    egg_id: PAPER_EGG_ID,
  },
  transferring: [SURVIVAL, CREATIVE, MINIGAMES],
} as const;
