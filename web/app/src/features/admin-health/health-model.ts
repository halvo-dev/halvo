// The health checks of SPEC-0010 D10 as the SPA shows them. The panel sends
// a check ID, a status and a `message_key` ("a translation key of the SPA,
// never free text"); the keys below are the SPA's catalog. The convention is
// `health.<check id>.<state>`; an unknown key falls back to the text of the
// check's status, so a newer panel never shows a raw key.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import { queryOptions } from "@tanstack/react-query";
import { api, type Schemas, unwrap } from "@/lib/api";
import { formatBytes } from "@/lib/format";

export type HealthReport = Schemas["HealthReport"];
export type HealthCheck = Schemas["HealthCheck"];
export type HealthCheckId = Schemas["HealthCheckID"];
export type HealthStatus = Schemas["HealthCheckStatus"];

export const healthKeys = { report: ["admin", "health"] as const };

export const healthQueryOptions = queryOptions({
  queryKey: healthKeys.report,
  queryFn: () => unwrap(api.GET("/api/application/health")),
  retry: false,
  staleTime: 60_000,
});

/** Every check ID of the contract, in the page's order (D10). */
export const CHECK_ORDER: readonly HealthCheckId[] = [
  "database",
  "job_queue",
  "scheduler",
  "disk_space",
  "panel_version",
  "daemons",
  "debug_mode",
  "mail",
  "recovery_key",
  "backup_gateway",
  "suspicious_backups",
  "admins_without_mfa",
];

const CHECK_TITLES: Record<HealthCheckId, MessageDescriptor> = {
  database: msg`Database`,
  job_queue: msg`Job queue`,
  scheduler: msg`Scheduler`,
  disk_space: msg`Panel disk space`,
  panel_version: msg`Panel version`,
  daemons: msg`Daemons`,
  debug_mode: msg`Debug logging`,
  mail: msg`Mail`,
  recovery_key: msg`Backup recovery key`,
  backup_gateway: msg`Backup gateway`,
  suspicious_backups: msg`Suspicious backups`,
  admins_without_mfa: msg`Admins without a second factor`,
};

const MESSAGES: Record<string, MessageDescriptor> = {
  "health.database.ok": msg`The database answers quickly.`,
  "health.database.slow": msg`The database answers slowly.`,
  "health.database.unreachable": msg`The database does not answer.`,
  "health.job_queue.ok": msg`Background jobs run on time.`,
  "health.job_queue.stuck": msg`Background jobs have been stuck for more than 15 minutes.`,
  "health.job_queue.backlog": msg`Many background jobs are waiting for a retry.`,
  "health.scheduler.ok": msg`The scheduler ran in the last 2 minutes.`,
  "health.scheduler.stale": msg`The scheduler has not run for more than 2 minutes. Schedules and timed jobs do not start.`,
  "health.disk_space.ok": msg`The data and log directories have enough free space.`,
  "health.disk_space.low": msg`The data or log directory has less than {min_free} or 5 % free space.`,
  "health.panel_version.ok": msg`The panel version is shown below.`,
  "health.daemons.ok": msg`Every node is online and speaks the panel's contract version.`,
  "health.daemons.outdated": msg`Some nodes run a daemon or contract version other than the panel's.`,
  "health.daemons.offline": msg`Some nodes have been offline for more than 5 minutes.`,
  "health.debug_mode.ok": msg`Debug logging is off.`,
  "health.debug_mode.on": msg`Debug logging is on. The panel log grows faster; turn it off when you are done.`,
  "health.mail.ok": msg`An SMTP server is set up.`,
  "health.mail.not_configured": msg`No SMTP server is set up: no password reset, account setup or notification mails are sent.`,
  "health.recovery_key.ok": msg`The backup recovery key is set up.`,
  "health.recovery_key.missing": msg`No backup recovery key is set up. Backups cannot be restored after losing the panel.`,
  "health.backup_gateway.ok": msg`The backup gateway is reachable.`,
  "health.backup_gateway.unreachable": msg`The backup gateway is not reachable.`,
  // SPEC-0006 D120, D123: the panel profile (TASK-0415); the count comes from
  // the detail of the same name (COUNTED_MESSAGES).
  "health.backup_gateway.profile_failing": msg`{profile_failing, plural, one {The panel profile could not be written to # backup target. Changes to settings are still saved; the panel retries writing the profile.} other {The panel profile could not be written to # backup targets. Changes to settings are still saved; the panel retries writing the profile.}}`,
  "health.backup_gateway.profile_daemon_outdated": msg`{profile_daemon_outdated, plural, one {# node runs a daemon that is too old for the panel profile, so no profile is written there. Update the daemon on this node.} other {# nodes run a daemon that is too old for the panel profile, so no profile is written there. Update the daemon on these nodes.}}`,
  "health.suspicious_backups.ok": msg`No suspicious backups.`,
  "health.suspicious_backups.found": msg`Some backups look suspicious. Review them under Backups.`,
  "health.suspicious_backups.integrity": msg`A backup repository failed its integrity check. Pruning it is stopped until the check passes; check the panel log.`,
  "health.admins_without_mfa.ok": msg`Every admin has a second factor.`,
  "health.admins_without_mfa.found": msg`Some admins have no second factor.`,
};

const STATUS_FALLBACK: Record<HealthStatus, MessageDescriptor> = {
  ok: msg`No problem found.`,
  warning: msg`Needs attention.`,
  failed: msg`Failed.`,
};

/** The SPA's message keys (the contract leaves their catalog to the SPA). */
export const HEALTH_MESSAGE_KEYS: readonly string[] = Object.keys(MESSAGES);

export function checkTitle(i18n: I18n, id: HealthCheckId): string {
  const descriptor = CHECK_TITLES[id];
  return descriptor === undefined ? id : i18n._(descriptor);
}

/** `health.<id>.error`: the check itself erred or timed out (the panel's health.go). */
function isCheckError(key: string): boolean {
  const [prefix, id, state, ...rest] = key.split(".");
  return (
    prefix === "health" &&
    rest.length === 0 &&
    state === "error" &&
    CHECK_ORDER.includes(id as HealthCheckId)
  );
}

const CHECK_ERROR = msg`The check itself could not run.`;

/**
 * Messages that name a count: the key's detail of the same name. Without a
 * well-formed count the message falls back to the status text, so a row
 * never shows a placeholder.
 */
const COUNTED_MESSAGES: Readonly<Record<string, string>> = {
  "health.backup_gateway.profile_failing": "profile_failing",
  "health.backup_gateway.profile_daemon_outdated": "profile_daemon_outdated",
};

export function checkMessage(
  i18n: I18n,
  check: Pick<HealthCheck, "message_key" | "status"> & Partial<Pick<HealthCheck, "details">>,
): string {
  let descriptor = Object.hasOwn(MESSAGES, check.message_key)
    ? MESSAGES[check.message_key]
    : isCheckError(check.message_key)
      ? CHECK_ERROR
      : undefined;
  // The sizes of the check texts come from the unit formatter (SPEC-0014 D40).
  const values: Record<string, string | number> = {
    min_free: formatBytes(1024 ** 3, i18n.locale),
  };
  const counted = Object.hasOwn(COUNTED_MESSAGES, check.message_key)
    ? COUNTED_MESSAGES[check.message_key]
    : undefined;
  if (counted !== undefined) {
    const value = count({ details: check.details ?? [] }, counted);
    if (value === undefined) descriptor = undefined;
    else values[counted] = value;
  }
  return i18n._({ ...(descriptor ?? STATUS_FALLBACK[check.status]), values });
}

export function statusLabel(i18n: I18n, status: HealthStatus): string {
  switch (status) {
    case "ok":
      return i18n._(msg`OK`);
    case "warning":
      return i18n._(msg`Warning`);
    case "failed":
      return i18n._(msg`Failed`);
  }
}

/** Checks sorted: failed first, then warnings, then OK; within a status in CHECK_ORDER. */
export function sortChecks(checks: readonly HealthCheck[]): HealthCheck[] {
  const rank: Record<HealthStatus, number> = { failed: 0, warning: 1, ok: 2 };
  const order = (id: HealthCheckId) => {
    const index = CHECK_ORDER.indexOf(id);
    return index === -1 ? CHECK_ORDER.length : index;
  };
  return checks.toSorted((a, b) => rank[a.status] - rank[b.status] || order(a.id) - order(b.id));
}

// --- P-06: the status board (TASK-0287) ----------------------------------------------

export type HealthGroupId = "nodes" | "background" | "data" | "security" | "services" | "other";

const GROUPS: readonly { id: HealthGroupId; checks: readonly HealthCheckId[] }[] = [
  { id: "nodes", checks: ["daemons", "panel_version"] },
  { id: "background", checks: ["job_queue", "scheduler"] },
  { id: "data", checks: ["database", "disk_space", "recovery_key"] },
  { id: "security", checks: ["admins_without_mfa", "suspicious_backups", "debug_mode"] },
  { id: "services", checks: ["mail", "backup_gateway"] },
];

const GROUP_TITLES: Record<HealthGroupId, MessageDescriptor> = {
  nodes: msg`Nodes and daemons`,
  background: msg`Background work`,
  data: msg`Data and storage`,
  security: msg`Security`,
  services: msg`Services`,
  other: msg`Other checks`,
};

export function groupTitle(i18n: I18n, id: HealthGroupId): string {
  return i18n._(GROUP_TITLES[id]);
}

export interface HealthGroup {
  id: HealthGroupId;
  /** The worst status in the group. */
  status: HealthStatus;
  /** Failed and warning checks, failed first. */
  attention: HealthCheck[];
  /** Checks without a finding, in page order. */
  ok: HealthCheck[];
}

const RANK: Record<HealthStatus, number> = { failed: 0, warning: 1, ok: 2 };

/**
 * The checks by area (P-06): groups with a failed check first, then those
 * with a warning, then the rest, each in its fixed order. A check ID the SPA
 * does not know (a newer panel) lands in "Other checks"; empty groups are left out.
 */
export function groupChecks(checks: readonly HealthCheck[]): HealthGroup[] {
  const known = new Set<string>(GROUPS.flatMap((group) => group.checks));
  const buckets = [
    ...GROUPS.map((group) => ({
      id: group.id,
      checks: checks.filter((check) => group.checks.includes(check.id)),
    })),
    { id: "other" as const, checks: checks.filter((check) => !known.has(check.id)) },
  ];
  const groups: HealthGroup[] = [];
  for (const bucket of buckets) {
    if (bucket.checks.length === 0) continue;
    const sorted = sortChecks(bucket.checks);
    const status = sorted[0]?.status ?? "ok";
    groups.push({
      id: bucket.id,
      status,
      attention: sorted.filter((check) => check.status !== "ok"),
      ok: sorted.filter((check) => check.status === "ok"),
    });
  }
  // Array.prototype.sort is stable: equal ranks keep the fixed group order.
  return groups.sort((a, b) => RANK[a.status] - RANK[b.status]);
}

/** A detail value as a whole non-negative number, or undefined (S-13: details are only counts, sizes, …). */
function count(check: Pick<HealthCheck, "details">, name: string): number | undefined {
  const detail = check.details.find((entry) => entry.name === name);
  if (detail === undefined || !/^\d{1,16}$/.test(detail.value)) return undefined;
  const value = Number(detail.value);
  return Number.isSafeInteger(value) ? value : undefined;
}

function text(check: Pick<HealthCheck, "details">, name: string): string | undefined {
  return check.details.find((entry) => entry.name === name)?.value;
}

/** "vor 2 Minuten" / "2 minutes ago", in the largest whole unit up to days. */
export function formatAgo(seconds: number, locale: string): string {
  const format = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  const s = Math.max(0, Math.round(seconds));
  if (s < 60) return format.format(-s, "second");
  if (s < 3600) return format.format(-Math.floor(s / 60), "minute");
  if (s < 86_400) return format.format(-Math.floor(s / 3600), "hour");
  return format.format(-Math.floor(s / 86_400), "day");
}

/**
 * Human sentences from a check's details (P-06): counts, sizes in the unit
 * setting, durations. Details the SPA does not know stay only in the raw
 * disclosure, so a newer panel never shows a raw name here.
 */
export function detailSentences(i18n: I18n, check: HealthCheck): string[] {
  const locale = i18n.locale;
  const n = (value: number) => new Intl.NumberFormat(locale).format(value);
  const out: string[] = [];
  if (isCheckError(check.message_key)) {
    const kind = text(check, "error");
    if (kind === "timeout") out.push(i18n._(msg`It did not finish within 5 seconds.`));
    else if (kind === "internal")
      out.push(i18n._(msg`It ran into an internal error; the panel log has the details.`));
    return out;
  }
  switch (check.id) {
    case "database": {
      const ms = count(check, "latency_ms");
      if (ms !== undefined) {
        const duration = new Intl.NumberFormat(locale, {
          style: "unit",
          unit: "millisecond",
          unitDisplay: "short",
        }).format(ms);
        out.push(i18n._(msg`Answered in ${duration}.`));
      }
      break;
    }
    case "job_queue": {
      const stuck = count(check, "stuck");
      const retryable = count(check, "retryable");
      if (stuck !== undefined && stuck > 0) {
        const value = n(stuck);
        out.push(
          stuck === 1
            ? i18n._(msg`1 job has been running for too long.`)
            : i18n._(msg`${value} jobs have been running for too long.`),
        );
      }
      if (retryable !== undefined && retryable > 0) {
        const value = n(retryable);
        out.push(
          retryable === 1
            ? i18n._(msg`1 job is waiting for a retry.`)
            : i18n._(msg`${value} jobs are waiting for a retry.`),
        );
      }
      if (stuck === 0 && retryable === 0) out.push(i18n._(msg`No job is waiting for a retry.`));
      break;
    }
    case "scheduler": {
      const age = count(check, "last_run_age_s");
      if (text(check, "state") === "starting") {
        out.push(i18n._(msg`The panel has just started; the first run is still due.`));
      } else if (text(check, "last_run") === "never") {
        out.push(i18n._(msg`It has never run.`));
      } else if (age !== undefined) {
        const ago = formatAgo(age, locale);
        out.push(i18n._(msg`Last run ${ago}.`));
      }
      break;
    }
    case "disk_space": {
      const percent = (value: number) =>
        new Intl.NumberFormat(locale, { style: "percent" }).format(value / 100);
      for (const dir of ["data", "log"] as const) {
        const bytes = count(check, `${dir}.free_bytes`);
        const share = count(check, `${dir}.free_percent`);
        if (bytes === undefined) continue;
        const free = formatBytes(bytes, locale);
        const part = share === undefined ? undefined : percent(share);
        if (dir === "data") {
          out.push(
            part === undefined
              ? i18n._(msg`Data directory: ${free} free.`)
              : i18n._(msg`Data directory: ${free} free (${part}).`),
          );
        } else {
          out.push(
            part === undefined
              ? i18n._(msg`Log directory: ${free} free.`)
              : i18n._(msg`Log directory: ${free} free (${part}).`),
          );
        }
      }
      break;
    }
    case "panel_version": {
      const version = text(check, "version");
      const contract = text(check, "contract");
      if (version !== undefined && contract !== undefined)
        out.push(i18n._(msg`Halvo ${version}, contract version ${contract}.`));
      else if (version !== undefined) out.push(i18n._(msg`Halvo ${version}.`));
      break;
    }
    case "daemons": {
      const nodes = count(check, "nodes");
      const offline = count(check, "offline");
      const outdated = count(check, "outdated");
      if (nodes === undefined) break;
      const total = n(nodes);
      if (offline !== undefined && offline > 0) {
        const value = n(offline);
        out.push(
          offline === 1
            ? i18n._(msg`1 of ${total} nodes has been offline for more than 5 minutes.`)
            : i18n._(msg`${value} of ${total} nodes have been offline for more than 5 minutes.`),
        );
      }
      if (outdated !== undefined && outdated > 0) {
        const value = n(outdated);
        out.push(
          outdated === 1
            ? i18n._(msg`1 node runs another daemon or contract version.`)
            : i18n._(msg`${value} nodes run another daemon or contract version.`),
        );
      }
      if (offline === 0 && outdated === 0) {
        out.push(
          nodes === 0
            ? i18n._(msg`No node is set up yet.`)
            : nodes === 1
              ? i18n._(msg`The node is online.`)
              : i18n._(msg`All ${total} nodes are online.`),
        );
      }
      break;
    }
    case "recovery_key": {
      const missing = count(check, "repositories_without_recovery");
      if (missing !== undefined && missing > 0) {
        const value = n(missing);
        out.push(
          missing === 1
            ? i18n._(msg`1 backup repository is not covered by the recovery key yet.`)
            : i18n._(msg`${value} backup repositories are not covered by the recovery key yet.`),
        );
      }
      break;
    }
    case "backup_gateway": {
      const targets = count(check, "targets");
      const unreachable = count(check, "unreachable");
      if (targets === undefined) break;
      const total = n(targets);
      if (unreachable !== undefined && unreachable > 0) {
        const value = n(unreachable);
        out.push(
          unreachable === 1
            ? i18n._(msg`1 of ${total} backup targets was unreachable in its last backup.`)
            : i18n._(
                msg`${value} of ${total} backup targets were unreachable in their last backup.`,
              ),
        );
      } else if (targets === 0) {
        out.push(i18n._(msg`No remote backup target is set up.`));
      } else {
        out.push(
          targets === 1
            ? i18n._(msg`The backup target was reachable in the last 24 hours.`)
            : i18n._(msg`All ${total} backup targets were reachable in the last 24 hours.`),
        );
      }
      break;
    }
    case "suspicious_backups": {
      const refused = count(check, "integrity_refused");
      const unreviewed = count(check, "unreviewed");
      if (refused !== undefined && refused > 0) {
        const value = n(refused);
        out.push(
          refused === 1
            ? i18n._(msg`1 repository failed its integrity check.`)
            : i18n._(msg`${value} repositories failed their integrity check.`),
        );
      }
      if (unreviewed !== undefined && unreviewed > 0) {
        const value = n(unreviewed);
        out.push(
          unreviewed === 1
            ? i18n._(msg`1 suspicious finding is not reviewed yet.`)
            : i18n._(msg`${value} suspicious findings are not reviewed yet.`),
        );
      }
      break;
    }
    case "admins_without_mfa": {
      const admins = count(check, "admins");
      if (admins !== undefined && admins > 0) {
        const value = n(admins);
        out.push(
          admins === 1
            ? i18n._(msg`1 admin has no second factor.`)
            : i18n._(msg`${value} admins have no second factor.`),
        );
      }
      break;
    }
    default:
      break;
  }
  return out;
}

/** The hero sentence (P-06): "1 check failed, 2 warnings" or "Every check passed". */
export function summarySentence(
  i18n: I18n,
  report: Pick<HealthReport, "failed_count" | "warning_count" | "checks">,
): string {
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const failed = report.failed_count;
  const warnings = report.warning_count;
  const failedText =
    failed === 1 ? i18n._(msg`1 check failed`) : i18n._(msg`${n(failed)} checks failed`);
  const warningText =
    warnings === 1 ? i18n._(msg`1 warning`) : i18n._(msg`${n(warnings)} warnings`);
  if (failed > 0 && warnings > 0) return i18n._(msg`${failedText}, ${warningText}`);
  if (failed > 0) return failedText;
  if (warnings > 0) return warningText;
  const total = n(report.checks.length);
  return i18n._(msg`All ${total} checks passed`);
}

export type HealthLinkTarget =
  | "/admin/nodes"
  | "/admin/logs"
  | "/admin/settings"
  | "/admin/settings/mail"
  | "/admin/backups"
  | "/admin/backups/recovery"
  | "/admin/users";

export interface HealthLink {
  to: HealthLinkTarget;
  permission:
    | "admin.nodes.read"
    | "admin.logs.read"
    | "admin.settings.read"
    | "admin.backups.read"
    | "admin.users.read";
  label: MessageDescriptor;
}

const LINKS: Partial<Record<HealthCheckId, HealthLink>> = {
  daemons: { to: "/admin/nodes", permission: "admin.nodes.read", label: msg`Open the nodes` },
  job_queue: { to: "/admin/logs", permission: "admin.logs.read", label: msg`Open the panel log` },
  scheduler: { to: "/admin/logs", permission: "admin.logs.read", label: msg`Open the panel log` },
  database: { to: "/admin/logs", permission: "admin.logs.read", label: msg`Open the panel log` },
  disk_space: { to: "/admin/logs", permission: "admin.logs.read", label: msg`Open the panel log` },
  debug_mode: {
    to: "/admin/settings",
    permission: "admin.settings.read",
    label: msg`Open the settings`,
  },
  mail: {
    to: "/admin/settings/mail",
    permission: "admin.settings.read",
    label: msg`Open the mail settings`,
  },
  recovery_key: {
    to: "/admin/backups/recovery",
    permission: "admin.backups.read",
    label: msg`Open backup recovery`,
  },
  backup_gateway: {
    to: "/admin/backups",
    permission: "admin.backups.read",
    label: msg`Open the backups`,
  },
  suspicious_backups: {
    to: "/admin/backups",
    permission: "admin.backups.read",
    label: msg`Open the backups`,
  },
  admins_without_mfa: {
    to: "/admin/users",
    permission: "admin.users.read",
    label: msg`Open the users`,
  },
};

/** Where to act on a check that needs attention; a check that erred points to the log. */
export function checkLink(check: Pick<HealthCheck, "id" | "message_key">): HealthLink | undefined {
  if (isCheckError(check.message_key)) return LINKS.job_queue;
  return LINKS[check.id];
}

/**
 * Checks whose message only says in general what the detail sentences say
 * exactly ("Some nodes are offline" vs "1 of 3 nodes …"); with sentences the
 * message is left out, so a row never says the same thing twice.
 */
const SENTENCES_REPLACE_MESSAGE: ReadonlySet<HealthCheckId> = new Set<HealthCheckId>([
  "daemons",
  "job_queue",
  "scheduler",
  "admins_without_mfa",
  "backup_gateway",
  "suspicious_backups",
]);

/** The text of a check row: the message (unless the facts say it exactly) and the facts. */
export function checkLines(
  i18n: I18n,
  check: HealthCheck,
): { message: string | undefined; facts: string[] } {
  const facts = detailSentences(i18n, check);
  // A counted message (the panel profile hints) says what no detail sentence says.
  const replaced =
    facts.length > 0 &&
    !isCheckError(check.message_key) &&
    !Object.hasOwn(COUNTED_MESSAGES, check.message_key) &&
    SENTENCES_REPLACE_MESSAGE.has(check.id);
  return { message: replaced ? undefined : checkMessage(i18n, check), facts };
}
