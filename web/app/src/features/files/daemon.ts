// Types and failures of the daemon File API (SPEC-0003 § 3). Every call goes
// through the generated `createDaemonClient`; this module only turns its
// results into values or `DaemonError`s, like `unwrap` does for the panel.
import type { DaemonProblem, daemonComponents } from "@halvo/api-client";
import { problems } from "@halvo/api-client";

type DaemonSchemas = daemonComponents["schemas"];
export type FileEntry = DaemonSchemas["Entry"];
export type EntryList = DaemonSchemas["EntryList"];
export type Usage = DaemonSchemas["Usage"];
export type MoveItem = DaemonSchemas["MoveItem"];
export type MoveResult = DaemonSchemas["MoveResult"];
export type DeleteResult = DaemonSchemas["DeleteResult"];
export type FileOperation = DaemonSchemas["FileOperation"];
export type FileOperationState = DaemonSchemas["FileOperationState"];
export type ArchiveFormat = DaemonSchemas["ArchiveFormat"];
export type ExtractionMode = DaemonSchemas["ExtractionMode"];
export type FieldError = DaemonSchemas["FieldError"];
export type CopyResult = DaemonSchemas["CopyResult"];
export type SearchResult = DaemonSchemas["SearchResult"];
export type SearchEntry = DaemonSchemas["SearchEntry"];
export type PullRequest = DaemonSchemas["PullRequest"];

/** Final states of a file operation (§ 4); `cleaning` is not final. */
export const FINAL_OPERATION_STATES: ReadonlySet<FileOperationState> = new Set([
  "succeeded",
  "failed",
  "canceled",
]);

const PROBLEM_TYPE_PREFIX = "urn:halvo:problem:";

/** The catalog code of an `ItemError` / `error_type` value (a code or a problem type URI). */
export function itemErrorCode(value: string): string {
  return value.startsWith(PROBLEM_TYPE_PREFIX) ? value.slice(PROBLEM_TYPE_PREFIX.length) : value;
}

function isDaemonProblem(value: unknown): value is DaemonProblem {
  return (
    typeof value === "object" &&
    value !== null &&
    "code" in value &&
    typeof value.code === "string" &&
    Object.hasOwn(problems, value.code) &&
    "status" in value &&
    typeof value.status === "number"
  );
}

function retryAfter(header: string | null): number | undefined {
  if (header === null || !/^\d+$/.test(header.trim())) return undefined;
  return Number(header.trim());
}

/**
 * A failed File API request. Only the status, the catalog code, the field
 * pointers and `Retry-After` are kept; never a token, a body or a header value
 * other than those (S-13).
 */
export class DaemonError extends Error {
  readonly status: number;
  readonly code: string | undefined;
  readonly fieldErrors: readonly FieldError[];
  readonly retryAfterSeconds: number | undefined;

  constructor(status: number, problem: DaemonProblem | undefined, retryAfterSeconds?: number) {
    super(`File request failed with status ${status}${problem ? ` (${problem.code})` : ""}`);
    this.name = "DaemonError";
    this.status = status;
    this.code = problem?.code;
    this.fieldErrors = problem?.errors ?? [];
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

export function isDaemonError(error: unknown, code?: string): error is DaemonError {
  return error instanceof DaemonError && (code === undefined || error.code === code);
}

export type DaemonResult<T> =
  | { data: T; error?: never; response: Response }
  | { data?: never; error?: unknown; response: Response };

/** The failure of a File API result, or undefined when it succeeded. */
export function daemonFailure(result: {
  error?: unknown;
  response: Response;
}): DaemonError | undefined {
  if (result.response.ok) return undefined;
  return new DaemonError(
    result.response.status,
    isDaemonProblem(result.error) ? result.error : undefined,
    retryAfter(result.response.headers.get("Retry-After")),
  );
}

/** Resolves to the success body or throws a `DaemonError` with the problem code. */
export function unwrapDaemon<T>(result: DaemonResult<T>): T {
  const failure = daemonFailure(result);
  if (failure !== undefined) throw failure;
  return result.data as T;
}

/** The token was rejected because it is old: a new one may help once (§ 2.5). */
export function isTokenRenewable(result: { error?: unknown; response: Response }): boolean {
  if (result.response.status !== 401 || !isDaemonProblem(result.error)) return false;
  return result.error.code === "token_expired" || result.error.code === "session_revoked";
}
