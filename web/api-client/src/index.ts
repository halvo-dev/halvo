// Thin wrapper around the generated panel API types, reviewed in TASK-0007.
// src/schema.ts is generated from contracts/openapi/panel.yaml by `task gen`
// (pnpm --filter @halvo/api-client run gen) and src/errors.ts from
// contracts/errors.yaml by `go run ./tools/gen`; never edit either by hand.
// src/daemon-schema.ts is generated from contracts/openapi/daemon.yaml, the
// daemon File API (SPEC-0003 D22), the same way.
// All data fetching in web/app goes through this client (AGENTS.md §8).
import createClient, { type ClientOptions } from "openapi-fetch";
import type {
  components as daemonComponents,
  operations as daemonOperations,
  paths as daemonPaths,
} from "./daemon-schema";
import type { components, operations, paths } from "./schema";

export type { components, operations, paths };
export type { daemonComponents, daemonOperations, daemonPaths };
export {
  operationErrors,
  type ProblemCode,
  type ProblemDefinition,
  problems,
} from "./errors";
export * from "./egg";
export {
  type RecoveryFile,
  type RecoveryKnownAnswerVector,
  type RepositoryPathsFile,
  type RepositoryPathVector,
  type ServerDescription as BackupServerDescriptionFile,
  recoveryKnownAnswer,
  repositoryPathVectors,
} from "./backup";

/** The RFC 9457 problem body of every failed panel request. */
export type Problem = components["schemas"]["Problem"];

/** A typed client for the panel API. */
export type ApiClient = ReturnType<typeof createClient<paths>>;

/** Creates a typed client for the panel API (same origin by default). */
export function createApiClient(options: ClientOptions = {}): ApiClient {
  return createClient<paths>(options);
}

/** The RFC 9457 problem body of every failed File API request. */
export type DaemonProblem = daemonComponents["schemas"]["Problem"];

/** A typed client for one server's daemon File API. */
export type DaemonClient = ReturnType<typeof createClient<daemonPaths>>;

export interface DaemonClientOptions {
  /** FilesToken.base_url: `<node public_url>/api/servers/{server_id}/fs`. */
  baseUrl: string;
  /**
   * The files token, or a function that returns the current one so a
   * renewed token is used without a new client. It is sent only as
   * `Authorization: Bearer`, never in a URL (SPEC-0003 D8, S-13).
   */
  token: string | (() => string);
  /** Custom fetch (tests). */
  fetch?: ClientOptions["fetch"];
}

const fileApiBasePath = /^\/api\/servers\/srv_[0-9a-z]{26}\/fs$/;

/**
 * Creates a typed client for the daemon File API from a files token's
 * base_url. Requests go to the node's origin without cookies (the daemon
 * allows CORS only without credentials, D17) and keep the `{server_id}`
 * path parameter of the contract. Downloads use a form POST instead
 * (downloadFile, D8); this client does not send them.
 */
export function createDaemonClient(options: DaemonClientOptions): DaemonClient {
  const url = new URL(options.baseUrl);
  if (
    (url.protocol !== "https:" && url.protocol !== "http:") ||
    url.username !== "" ||
    url.password !== "" ||
    url.search !== "" ||
    url.hash !== "" ||
    !fileApiBasePath.test(url.pathname)
  ) {
    throw new Error("createDaemonClient: baseUrl is not a File API base URL");
  }
  const client = createClient<daemonPaths>({
    baseUrl: url.origin,
    credentials: "omit",
    cache: "no-store",
    ...(options.fetch ? { fetch: options.fetch } : {}),
  });
  const { token } = options;
  client.use({
    onRequest({ request }) {
      const current = typeof token === "function" ? token() : token;
      request.headers.set("Authorization", `Bearer ${current}`);
      return request;
    },
  });
  return client;
}

// The activity catalog has its own entry, "@halvo/api-client/activity": whatever
// this file exports is loaded with the sign-in page (web/app/scripts/entry-budget.ts).
export * from "./settings";
