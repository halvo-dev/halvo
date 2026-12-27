// Display helpers for activity events (SPEC-0008 D4, D5). Names and
// descriptions come from the generated catalog (contracts/activity.yaml);
// every value of an event is shown as plain text, never as markup (T-B07).

import { type ActivityName, activityCatalog, activityLabels } from "@halvo/api-client/activity";
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg } from "@lingui/core/macro";
import type { Schemas } from "@/lib/api";

export type ActivityEvent = Schemas["ActivityEvent"];
export type ActivityList = Schemas["ActivityList"];
/** The server projection (D4): user identities are `sub_…`, `owner` or null. */
export type ServerActivityEvent = Schemas["ServerActivityEvent"];
/** An event of any projection; the list renders both the same way. */
export type AnyActivityEvent = ActivityEvent | ServerActivityEvent;
export type ActivityScope = (typeof activityCatalog)[number]["scope"];
export type ActivitySubjectType = Schemas["ActivitySubjectType"];
type Actor = Schemas["ActivityActor"] | Schemas["ServerActivityActor"];

function isActivityName(name: string): name is ActivityName {
  return Object.hasOwn(activityLabels, name);
}

/**
 * The catalog description of an event in the UI language (without its final
 * period), or the raw name for an event this build does not know yet.
 */
export function activityLabel(name: string, locale: string): string {
  if (!isActivityName(name)) return name;
  const labels = activityLabels[name];
  const text = locale.startsWith("de") ? labels.de : labels.en;
  return text.replace(/\.$/u, "");
}

const subjectTypes: Record<ActivitySubjectType, MessageDescriptor> = {
  server: msg`Server`,
  user: msg`User`,
  backup: msg`Backup`,
  allocation: msg`Port`,
  subuser: msg`Subuser`,
  schedule: msg`Schedule`,
  task: msg`Task`,
  database: msg`Database`,
  database_host: msg`Database host`,
  node: msg`Node`,
  egg: msg`Egg`,
  backup_target: msg`Backup target`,
  webhook: msg`Webhook`,
  api_key: msg`API key`,
  passkey: msg`Passkey`,
  ssh_key: msg`SSH key`,
  identity: msg`External identity`,
  identity_provider: msg`Identity provider`,
  session: msg`Session`,
  role: msg`Admin role`,
  transfer: msg`Server transfer`,
  transfer_batch: msg`Transfer batch`,
  mount: msg`Mount`,
  update_run: msg`Update run`,
  egg_index_source: msg`Egg index source`,
};

export function subjectTypeLabel(i18n: I18n, type: ActivitySubjectType): string {
  const descriptor = subjectTypes[type];
  return descriptor === undefined ? type : i18n._(descriptor);
}

/** The server projection's marker for the server owner (D4, SPEC-0005 D52). */
export const OWNER_MARKER = "owner";

/** The server owner in the server projection, with the name when it is sent. */
export function ownerLabel(i18n: I18n, name: string | null): string {
  return name !== null ? i18n._(msg`${name} (server owner)`) : i18n._(msg`Server owner`);
}

/** SFTP events: an actor without a name is the SFTP access, not a person. */
const SFTP_EVENT = /^server:sftp\./u;

/**
 * Who caused an event, as a name: a user, an API key, the system or a node.
 * Never a raw ID (TASK-0438): without a name, a subuser reads "Unknown
 * subuser", an actor without any identity "SFTP access" in an SFTP event and
 * "Deleted user" otherwise; the ID stays in the event's details. `event` (the
 * event name) picks the SFTP fallback.
 */
export function actorLabel(i18n: I18n, actor: Actor, event?: string): string {
  const { name } = actor;
  switch (actor.kind) {
    case "user":
      if (actor.id === OWNER_MARKER) return ownerLabel(i18n, name);
      if (name !== null) return name;
      if (actor.id?.startsWith("sub_") === true) return i18n._(msg`Unknown subuser`);
      // No identity at all: an SFTP session, else a user who is gone.
      if (event !== undefined && SFTP_EVENT.test(event)) return i18n._(msg`SFTP access`);
      return i18n._(msg`Deleted user`);
    case "api_key":
      return name !== null ? i18n._(msg`API key ${name}`) : i18n._(msg`API key`);
    case "node":
      return name !== null ? i18n._(msg`Node ${name}`) : i18n._(msg`Node`);
    case "system":
      return i18n._(msg`System`);
    default:
      // A kind a newer panel sends that this build does not know yet.
      return name ?? i18n._(msg`Unknown actor`);
  }
}

/** One property value as text: numbers in the locale, lists comma-separated. */
export function propertyText(i18n: I18n, value: unknown): string {
  if (value === null || value === undefined) return "–";
  if (typeof value === "number") return new Intl.NumberFormat(i18n.locale).format(value);
  if (typeof value === "boolean") return value ? i18n._(msg`Yes`) : i18n._(msg`No`);
  if (typeof value === "string") return value === "" ? i18n._(msg`(empty)`) : value;
  if (Array.isArray(value)) {
    return value.length === 0
      ? i18n._(msg`(none)`)
      : value.map((item) => propertyText(i18n, item)).join(", ");
  }
  return JSON.stringify(value);
}

/** The recorded properties in a stable order (by key), without absent ones. */
export function propertyEntries(properties: ActivityEvent["properties"]): [string, unknown][] {
  return Object.entries(properties as Record<string, unknown>)
    .filter(([, value]) => value !== undefined)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}

/**
 * The catalog events of the given scopes, sorted by name (so the events of one
 * resource stay together); the test-only `halvo:webhook.test` is never listed.
 */
export function catalogEventNames(scopes: readonly ActivityScope[]): ActivityName[] {
  return activityCatalog
    .filter((entry) => scopes.includes(entry.scope) && !("test_only" in entry && entry.test_only))
    .map((entry) => entry.name)
    .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
}

/** Whether `name` is a catalog event this build knows (a URL value is untrusted). */
export function isKnownEvent(name: string): name is ActivityName {
  return isActivityName(name);
}

/**
 * TASK-0438: the server projection names no subuser (D4, only `sub_…`). With
 * the server's subuser list at hand, the actors and the user and subuser
 * subjects get their e-mail as the name; the IDs stay for the details.
 */
export function withSubuserNames<E extends AnyActivityEvent>(
  events: E[],
  names: ReadonlyMap<string, string> | undefined,
): E[] {
  if (names === undefined || names.size === 0) return events;
  const nameOf = (id: string | null, name: string | null) =>
    name === null && id !== null ? (names.get(id) ?? null) : name;
  return events.map((event) => {
    const actorName = nameOf(event.actor.id, event.actor.name);
    const subjects = event.subjects.map((subject) =>
      subject.type === "user" || subject.type === "subuser"
        ? { ...subject, name: nameOf(subject.id, subject.name) }
        : subject,
    );
    return { ...event, actor: { ...event.actor, name: actorName }, subjects } as E;
  });
}
