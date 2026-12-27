// SPEC-0011 transfers in the UI (TASK-0109): the state machine of D1, D24 and
// D37 as the pages need it — which states are terminal, which may be canceled
// (before `committing`, D9) or reverted (`commit_failed` only, D24) — and the
// progress numbers of one transfer. The panel decides every action (S-01);
// these only decide what the UI offers and how it explains a disabled action.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { ApiError, type Schemas } from "@/lib/api";

export type Transfer = Schemas["Transfer"];
export type TransferState = Schemas["TransferState"];
export type TransferPhase = Schemas["TransferPhase"];
export type TransferBatch = Schemas["TransferBatch"];
export type TransferBatchEntry = Schemas["TransferBatchEntry"];
export type TransferCreate = Schemas["TransferCreate"];
export type TransferBatchCreate = Schemas["TransferBatchCreate"];
export type AutoAllocationRequest = Schemas["AutoAllocationRequest"];

/** How often a page polls a non-terminal transfer or batch (the progress sample is ≤ 1/s, D22). */
export const TRANSFER_POLL_MS = 2_000;
/** The batch size bound of TransferBatchCreate (D12). */
export const BATCH_MAX_SERVERS = 100;

export const TERMINAL_STATES: readonly TransferState[] = ["done", "failed", "canceled", "reverted"];

/** States before `committing` (D9, D35(6)): cancel is allowed. */
const CANCELABLE: readonly TransferState[] = [
  "pending",
  "claimed",
  "source_stopped",
  "streaming",
  "verified",
];

export function isTerminal(state: TransferState): boolean {
  return TERMINAL_STATES.includes(state);
}

/**
 * What the cancel action looks like for a transfer: offered, already running
 * (`canceling`), refused because a revert runs (`reverting`, D37), or refused
 * because the commit started (409 `transfer_committing`, the negative case of
 * TASK-0109).
 */
export type CancelAvailability = "available" | "canceling" | "reverting" | "committing" | "ended";

export function cancelAvailability(state: TransferState): CancelAvailability {
  if (CANCELABLE.includes(state)) return "available";
  if (state === "canceling") return "canceling";
  if (state === "reverting") return "reverting";
  if (isTerminal(state)) return "ended";
  return "committing";
}

/** Only a terminal commit failure may be reverted to the source (D24). */
export function canRevert(state: TransferState): boolean {
  return state === "commit_failed";
}

export const STATE_LABELS: Record<TransferState, MessageDescriptor> = {
  pending: msg`Waiting`,
  claimed: msg`Target prepared`,
  source_stopped: msg`Server stopped`,
  streaming: msg`Copying data`,
  verified: msg`Data verified`,
  committing: msg`Committing on the target`,
  committed: msg`Committed`,
  source_cleaned: msg`Source cleaned up`,
  done: msg`Done`,
  failed: msg`Failed`,
  canceling: msg`Canceling`,
  canceled: msg`Canceled`,
  commit_failed: msg`Commit failed`,
  reverting: msg`Reverting`,
  reverted: msg`Reverted`,
};

export const PHASE_LABELS: Record<TransferPhase, MessageDescriptor> = {
  claimed: msg`The target node prepared an empty staging area.`,
  source_stopped: msg`The source node stopped the server and blocked writes.`,
  streaming: msg`The source node is sending the data.`,
  verifying: msg`The target node is checking the received data.`,
  verified: msg`The target node confirmed the data.`,
  publishing: msg`The target node is putting the data in place.`,
  published: msg`The data is in place on the target node.`,
};

export type StateTone = "neutral" | "good" | "warn" | "bad" | "busy";

export function stateTone(state: TransferState): StateTone {
  switch (state) {
    case "done":
      return "good";
    case "failed":
    case "commit_failed":
      return "bad";
    case "canceled":
    case "reverted":
      return "neutral";
    case "canceling":
    case "reverting":
      return "warn";
    default:
      return "busy";
  }
}

/**
 * The share of the measured bytes that arrived, 0–100, or undefined before the
 * source measured the size (D30: `bytes_total` is 0 until then).
 */
export function progressPercent(transfer: Pick<Transfer, "bytes_done" | "bytes_total">) {
  if (transfer.bytes_total <= 0) return undefined;
  const ratio = transfer.bytes_done / transfer.bytes_total;
  return Math.max(0, Math.min(100, Math.floor(ratio * 100)));
}

/** The node-local repository is deleted with the source cleanup unless it is taken (D7, D26). */
export function deletesNodeLocalBackups(takeRepository: boolean): boolean {
  return !takeRepository;
}

/** The switch for the node-local repository in both transfer requests. */
export const REPOSITORY_POINTER = "/take_node_local_repository";

/**
 * TASK-0654: the panel refuses to move a server whose node-local backups lie in
 * several targets, because a transfer can take only one along and would delete
 * the others. Names the server and the ways out; undefined for any other error.
 *
 * A batch is refused as a whole at the first such server, and only the detail
 * says which one it is, by its ID.
 */
export function repositoryRefusal(
  i18n: I18n,
  error: unknown,
  servers: readonly { id: string; name: string }[],
): string | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (!error.fieldErrors.some((field) => field.pointer === REPOSITORY_POINTER)) return undefined;
  const refused =
    servers.length === 1 ? servers[0] : servers.find((server) => error.detail?.includes(server.id));
  const name = refused?.name;
  const why =
    name === undefined
      ? i18n._(
          msg`Nothing was started: one of the servers has backups in more than one node-local backup target, and a transfer can take only one of these along.`,
        )
      : i18n._(
          msg`Nothing was started: ${name} has backups in more than one node-local backup target, and a transfer can take only one of these along.`,
        );
  const wayOut = i18n._(
    msg`Download what you want to keep and delete the backups in all but one target. Or do not move the node-local backups along: then all of them are deleted.`,
  );
  return `${why} ${wayOut}`;
}

/** Ports as the auto strategy form edits them: empty means "no bound". */
export interface AutoDraft {
  ip: string;
  portStart: string;
  portEnd: string;
  dedicatedIp: boolean;
}

export const EMPTY_AUTO: AutoDraft = { ip: "", portStart: "", portEnd: "", dedicatedIp: false };

function port(value: string): number | null | "invalid" {
  const trimmed = value.trim();
  if (trimmed === "") return null;
  const number = Number(trimmed);
  return Number.isInteger(number) && number >= 1 && number <= 65_535 ? number : "invalid";
}

/** Field pointers of an invalid auto draft (relative to the `auto` object). */
export function autoDraftErrors(draft: AutoDraft): Set<"ip" | "port_start" | "port_end"> {
  const errors = new Set<"ip" | "port_start" | "port_end">();
  const start = port(draft.portStart);
  const end = port(draft.portEnd);
  if (start === "invalid") errors.add("port_start");
  if (end === "invalid") errors.add("port_end");
  if (typeof start === "number" && typeof end === "number" && end < start) errors.add("port_end");
  if (draft.ip.trim().length > 45) errors.add("ip");
  return errors;
}

/** AutoAllocationRequest.count is 1–20. */
export const AUTO_COUNT_MAX = 20;

/**
 * The `auto` request of a valid draft. For one server `count` is its number
 * of allocations (D2: as many as it has): the panel takes a sent count as is
 * (TASK-0105), so the dialog offers the automatic choice only up to
 * AUTO_COUNT_MAX allocations. A batch sends 1: the panel ignores `count` there
 * and picks as many as each server has (D12).
 */
export function autoRequest(draft: AutoDraft, count = 1): AutoAllocationRequest {
  const start = port(draft.portStart);
  const end = port(draft.portEnd);
  return {
    ip: draft.ip.trim() === "" ? null : draft.ip.trim(),
    port_start: typeof start === "number" ? start : null,
    port_end: typeof end === "number" ? end : null,
    dedicated_ip: draft.dedicatedIp,
    count: Math.min(AUTO_COUNT_MAX, Math.max(1, count)),
  };
}
