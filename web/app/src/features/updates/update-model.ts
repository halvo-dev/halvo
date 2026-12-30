// The SPEC-0012 update model of the UI (TASK-0118; P-BASE-07, D-SYS-10):
// labels of the run states, steps, preflight items, node contract states and
// index states, which states are terminal, and the step order a run's
// progress is drawn from. Nothing here decides anything: the panel and the
// root helper do (S-01).
import type { MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import type { Tone } from "@/features/resources/resource-ui";
import type {
  NodeUpdateState,
  UpdateIndexState,
  UpdateOverview,
  UpdatePreflightCheck,
  UpdateRun,
  UpdateRunState,
  UpdateStep,
} from "@/lib/api";

/** How often a running update is followed (the helper writes its public state per step). */
export const UPDATE_POLL_MS = 2_000;

export const RUN_STATE_LABELS: Record<UpdateRunState, MessageDescriptor> = {
  requested: msg`Waiting to start`,
  running: msg`Running`,
  succeeded: msg`Updated, stable`,
  failed: msg`Failed, nothing changed`,
  rolled_back: msg`Rolled back`,
  rollback_failed: msg`Rollback failed`,
};

export function runTone(state: UpdateRunState): Tone {
  switch (state) {
    case "requested":
    case "running":
      return "busy";
    case "succeeded":
      return "good";
    case "failed":
    case "rolled_back":
      return "warn";
    case "rollback_failed":
      return "bad";
  }
}

export function isRunOpen(run: Pick<UpdateRun, "state">): boolean {
  return run.state === "requested" || run.state === "running";
}

/**
 * The update is applied and the new version answers; Halvo watches it for
 * about 30 seconds and still rolls back if it fails (TASK-0291). A node run
 * reaches `check` only once the new daemon has reconnected.
 */
export function isRunWatched(run: Pick<UpdateRun, "state" | "step">): boolean {
  return run.state === "running" && run.step === "check";
}

/** The run is downloading and verifying the package (no pre-staged copy yet). */
export function isRunDownloading(run: Pick<UpdateRun, "state" | "step" | "target">): boolean {
  return (
    run.state === "running" &&
    (run.target === "panel" ? run.step === "preflight" : run.step === "fetch")
  );
}

/** The label of the run's state badge: an applied, watched run reads as updated. */
export const WATCHED_LABEL: MessageDescriptor = msg`Updated, being watched`;

/**
 * A panel run held after a failed stability watch (TASK-0317, TASK-0329):
 * the update changed the schema (or its version cannot be read), so a
 * rollback would drop every change made since maintenance mode went off.
 * The helper keeps the new version, turns maintenance mode on again and ends
 * the run `rollback_failed` without ever entering the rollback step; a real
 * rollback failure always reaches step `rollback` first. The operator decides
 * on the server: HELD_KEEP_COMMAND or HELD_RESTORE_COMMAND.
 */
export function isRunHeld(
  run: Pick<UpdateRun, "target" | "state" | "step" | "failed_step">,
): boolean {
  return (
    run.target === "panel" &&
    run.state === "rollback_failed" &&
    run.step !== "rollback" &&
    (run.step === "check" || run.failed_step === "check")
  );
}

/** The label of a held run's state badge (warning tone, not a failure). */
export const HELD_LABEL: MessageDescriptor = msg`Update held: needs your decision`;

/** Keeps the new version of a held run and ends maintenance mode. */
export const HELD_KEEP_COMMAND = "sudo halvo update resolve";
/** Goes back to the previous version of a held run and drops every change since the update. */
export const HELD_RESTORE_COMMAND = "sudo halvo update rollback --restore-database";
/** The operator guide's section on a held run (docs/operator/updates.md). */
export const HELD_DOCS_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/updates.md#a-failed-stability-watch";

export function runBadge(run: Pick<UpdateRun, "target" | "state" | "step" | "failed_step">): {
  label: MessageDescriptor;
  tone: Tone;
  key: string;
} {
  if (isRunWatched(run)) return { label: WATCHED_LABEL, tone: "good", key: "watched" };
  if (isRunHeld(run)) return { label: HELD_LABEL, tone: "warn", key: "held" };
  return { label: RUN_STATE_LABELS[run.state], tone: runTone(run.state), key: run.state };
}

export const STEP_LABELS: Record<UpdateStep, MessageDescriptor> = {
  preflight: msg`Checks, download and verification`,
  maintenance_on: msg`Maintenance mode on`,
  dump: msg`Database backup`,
  cache: msg`Keep the installed package`,
  install: msg`Install the new package`,
  migrate: msg`Database migrations`,
  restart: msg`Restart`,
  health: msg`Health check`,
  maintenance_off: msg`Maintenance mode off`,
  fetch: msg`Download the release`,
  verify: msg`Verify the signature`,
  stage: msg`Prepare the installation`,
  check: msg`Stability watch (about 30 seconds)`,
  rollback: msg`Rollback`,
};

/** The steps of a panel run (D11) and of a node run (D16), in order. */
export const PANEL_STEPS: readonly UpdateStep[] = [
  "preflight",
  "maintenance_on",
  "dump",
  "cache",
  "install",
  "migrate",
  "restart",
  "health",
  "maintenance_off",
  "check",
];
export const NODE_STEPS: readonly UpdateStep[] = [
  "fetch",
  "verify",
  "stage",
  "install",
  "restart",
  "check",
];

export type StepProgress = "done" | "current" | "failed" | "pending" | "skipped";

/**
 * The state of every step of a run, from its current `step` and `failed_step`:
 * the steps before the current one are done; a finished run marks its failed
 * step; a rollback is listed after the regular steps when it happened (a
 * held run never rolled back, so it has no rollback row).
 */
export function stepProgress(run: UpdateRun): { step: UpdateStep; progress: StepProgress }[] {
  const order = run.target === "panel" ? PANEL_STEPS : NODE_STEPS;
  const rolledBack =
    run.state === "rolled_back" || (run.state === "rollback_failed" && !isRunHeld(run));
  const reached = run.step === null ? -1 : order.indexOf(run.step);
  const failedAt = run.failed_step === null ? -1 : order.indexOf(run.failed_step);
  const rows = order.map((step, index): { step: UpdateStep; progress: StepProgress } => {
    if (run.state === "succeeded") return { step, progress: "done" };
    if (failedAt >= 0) {
      if (index < failedAt) return { step, progress: "done" };
      if (index === failedAt) return { step, progress: "failed" };
      return { step, progress: "skipped" };
    }
    if (run.state === "requested" || reached < 0) return { step, progress: "pending" };
    if (index < reached) return { step, progress: "done" };
    if (index === reached) {
      return { step, progress: isRunOpen(run) ? "current" : "failed" };
    }
    return { step, progress: isRunOpen(run) ? "pending" : "skipped" };
  });
  if (rolledBack || run.step === "rollback") {
    rows.push({
      step: "rollback",
      progress:
        run.state === "rollback_failed"
          ? "failed"
          : run.state === "rolled_back"
            ? "done"
            : "current",
    });
  }
  return rows;
}

export const PREFLIGHT_LABELS: Record<UpdatePreflightCheck["check"], MessageDescriptor> = {
  artifact: msg`A package for this system exists`,
  min_upgrade_from: msg`The installed version can be updated directly`,
  disk_space: msg`Enough free disk space`,
  pg_dump_version: msg`The database backup tool fits the database`,
  no_other_run: msg`No other update is running`,
  release_keys: msg`Release keys are built in`,
  self_update: msg`Updating from the panel is allowed`,
  release_source: msg`The download address matches the update configuration`,
};

export const COMPATIBILITY_LABELS: Record<NodeUpdateState["compatibility"], MessageDescriptor> = {
  current: msg`Current`,
  previous: msg`Previous version, still supported`,
  outdated: msg`Outdated`,
  unknown: msg`Unknown`,
};

export function compatibilityTone(compatibility: NodeUpdateState["compatibility"]): Tone {
  switch (compatibility) {
    case "current":
      return "good";
    case "previous":
      return "neutral";
    case "outdated":
      return "bad";
    case "unknown":
      return "neutral";
  }
}

export const INDEX_STATE_LABELS: Record<UpdateIndexState["state"], MessageDescriptor> = {
  never_checked: msg`Not checked yet`,
  fresh: msg`Up to date`,
  expired: msg`Outdated`,
  invalid: msg`Not trusted`,
  unreachable: msg`Not reachable`,
};

/** A node can be offered an update: online, a known contract that knows the command, no open run. */
export function nodeUpdatable(node: NodeUpdateState): boolean {
  return (
    node.online &&
    (node.compatibility === "current" || node.compatibility === "previous") &&
    (node.run === null || !isRunOpen(node.run))
  );
}

/**
 * The daemon refused a node run because its own switch turns self-update off
 * (`HALVOD_SELF_UPDATE=disabled`, TASK-0317): the run failed with
 * `feature_unavailable`. The panel only learns the switch from such a run.
 */
export function isSelfUpdateOffRun(
  run: Pick<UpdateRun, "target" | "state" | "error_code">,
): boolean {
  return (
    run.target === "node" && run.state === "failed" && run.error_code === "feature_unavailable"
  );
}

/**
 * Self-update is turned off on this node: its latest run was refused that way
 * (TASK-0327). The state lasts until a newer run replaces that one.
 */
export function nodeSelfUpdateOff(node: Pick<NodeUpdateState, "run">): boolean {
  return node.run !== null && isSelfUpdateOffRun(node.run);
}

/** The operator guide's steps for a node with self-update turned off (docs/operator/updates.md). */
export const NODE_MANUAL_UPDATE_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/updates.md#a-node-with-self-update-turned-off";

/** The panel's open run, if any (newest first in `runs`). */
export function openPanelRun(overview: UpdateOverview): UpdateRun | undefined {
  return overview.runs.find((run) => run.target === "panel" && isRunOpen(run));
}

/** Whether anything on the page is still moving (polling while true). */
export function overviewBusy(overview: UpdateOverview): boolean {
  return (
    overview.maintenance ||
    overview.runs.some(isRunOpen) ||
    overview.nodes.some((node) => node.run !== null && isRunOpen(node.run))
  );
}

/**
 * The run that needs the operator: a failed rollback leaves maintenance on
 * (D12). A held run is not a failed rollback: see heldRun.
 */
export function rollbackFailedRun(overview: UpdateOverview): UpdateRun | undefined {
  return overview.runs.find((run) => run.state === "rollback_failed" && !isRunHeld(run));
}

/** The held panel run waiting for the operator's decision (TASK-0317), if any. */
export function heldRun(overview: UpdateOverview): UpdateRun | undefined {
  return overview.runs.find(isRunHeld);
}

/** The Compose path of D14: self-update is off, the operator pulls the new image. */
export const COMPOSE_UPDATE_COMMAND = "docker compose pull && docker compose up -d";

/** The package of the daemon's container image (docs/operator/docker-daemon.md). */
const DAEMON_IMAGE = "ghcr.io/halvo-dev/halvod";

/**
 * The line of the node's `.env` that names its image, as in the operator guide:
 * pinned by the digest, which the panel does not know. Docker refuses the line
 * until the placeholder is replaced.
 */
export function daemonImageLine(version: string | undefined): string {
  return `HALVOD_IMAGE=${DAEMON_IMAGE}:${version ?? "<version>"}@sha256:<digest>`;
}

/** The commands of the operator guide that replace the container of a node. */
export const DAEMON_IMAGE_COMMANDS = "docker compose pull\ndocker compose up -d";

/** The operator guide's update of a node in a container (docs/operator/docker-daemon.md). */
export const NODE_IMAGE_UPDATE_URL =
  "https://github.com/halvo-dev/halvo/blob/main/docs/operator/docker-daemon.md#update";
