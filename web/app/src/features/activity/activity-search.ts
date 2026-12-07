// URL search parsing of the activity routes (audit WEB-10). The routes'
// `validateSearch` stays in the entry chunk, so this module imports nothing at
// runtime: no catalog, no page code. It checks the shape of every value; the
// pages additionally keep only events the generated catalog knows
// (`validateAdminActivityFilters`, `validateServerActivitySearch`).
import type { ActivityScope, ActivitySubjectType } from "@/features/activity/activity-model";

export const ACTIVITY_SCOPES = [
  "server",
  "account",
  "admin",
] as const satisfies readonly ActivityScope[];
export const ACTIVITY_SUBJECT_TYPES = [
  "server",
  "user",
  "backup",
  "allocation",
  "subuser",
  "schedule",
  "task",
  "database",
  "database_host",
  "node",
  "egg",
  "backup_target",
  "webhook",
  "api_key",
] as const satisfies readonly ActivitySubjectType[];
/** ActivityGlobalID of the contract: a prefix and a UUIDv7 in lowercase Crockford base32, ≤ 64. */
const GLOBAL_ID = /^[a-z]+_[0-7][0-9abcdefghjkmnpqrstvwxyz]{25}$/;
const GLOBAL_ID_MAX = 64;
export const isGlobalId = (value: string) => value.length <= GLOBAL_ID_MAX && GLOBAL_ID.test(value);
export const SERVER_ID = /^srv_[0-7][0-9abcdefghjkmnpqrstvwxyz]{25}$/;
/** The shape of a catalog event name (`area:resource.action`); the catalog decides the rest. */
const EVENT_NAME = /^[a-z][a-z0-9_-]*:[a-z0-9_.-]+$/;
const EVENT_NAME_MAX = 128;
const isEventName = (value: string) => value.length <= EVENT_NAME_MAX && EVENT_NAME.test(value);

export interface AdminActivityFilters {
  event?: string;
  scope?: (typeof ACTIVITY_SCOPES)[number];
  actor_id?: string;
  subject_type?: ActivitySubjectType;
  subject_id?: string;
  server_id?: string;
  since?: string;
  until?: string;
}

export interface ServerActivitySearch {
  event?: string;
}

/**
 * An RFC 3339 `date-time` the panel accepts: `toISOString` writes years
 * outside 0000–9999 as `+010000-…`, which is not one, so such times are dropped.
 */
export function contractTime(time: number): string | undefined {
  if (Number.isNaN(time)) return undefined;
  const year = new Date(time).getUTCFullYear();
  return year >= 0 && year <= 9999 ? new Date(time).toISOString() : undefined;
}

function isoOrUndefined(value: unknown): string | undefined {
  return typeof value === "string" ? contractTime(Date.parse(value)) : undefined;
}

/** Keeps only well-formed filters from the URL (it is user input). */
export function parseAdminActivitySearch(search: Record<string, unknown>): AdminActivityFilters {
  const filters: AdminActivityFilters = {};
  if (typeof search.event === "string" && isEventName(search.event)) {
    filters.event = search.event;
  }
  const scope = ACTIVITY_SCOPES.find((candidate) => candidate === search.scope);
  if (scope !== undefined) filters.scope = scope;
  const subjectType = ACTIVITY_SUBJECT_TYPES.find((candidate) => candidate === search.subject_type);
  if (subjectType !== undefined) filters.subject_type = subjectType;
  for (const key of ["actor_id", "subject_id"] as const) {
    const value = search[key];
    if (typeof value === "string" && isGlobalId(value)) filters[key] = value;
  }
  if (typeof search.server_id === "string" && SERVER_ID.test(search.server_id)) {
    filters.server_id = search.server_id;
  }
  const since = isoOrUndefined(search.since);
  if (since !== undefined) filters.since = since;
  const until = isoOrUndefined(search.until);
  if (until !== undefined) filters.until = until;
  return filters;
}

/** A well-formed `server:*` event name from the URL, or no filter. */
export function parseServerActivitySearch(search: Record<string, unknown>): ServerActivitySearch {
  const event = search.event;
  return typeof event === "string" && isEventName(event) && event.startsWith("server:")
    ? { event }
    : {};
}
