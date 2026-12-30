// The browser side of the daemon File API (SPEC-0003 § 3, § 7). Every request
// is built by the generated `createDaemonClient`; this class only picks the
// token for the endpoint's scope, renews it once after `token_expired` or
// `session_revoked`, and turns results into values or `DaemonError`s.
import { createDaemonClient, type DaemonClient } from "@halvo/api-client";
import {
  type ArchiveFormat,
  type CopyResult,
  type DaemonResult,
  type DeleteResult,
  type EntryList,
  type ExtractionMode,
  type FileEntry,
  type FileOperation,
  isDaemonError,
  isTokenRenewable,
  type MoveItem,
  type MoveResult,
  type PullRequest,
  type SearchResult,
  unwrapDaemon,
} from "@/features/files/daemon";
import type { FilePermission, FilesToken, FilesTokenSource } from "@/features/files/files-token";
import { type UploadProgress, xhrFetch } from "@/features/files/xhr-fetch";
import { daemonFormAction, postTokenForm } from "@/lib/download";
import {
  guardNodeRequest,
  isNodeCertificateError,
  NodeCertificateError,
  nodeTrustOrigin,
  noteNewNodeOrigin,
} from "@/lib/node-trust";

/** What the tokens allow; it only decides what the UI offers (S-01). */
export interface FilesCapabilities {
  readContent: boolean;
  create: boolean;
  update: boolean;
  delete: boolean;
  /** Compress needs `files.archive` and `files.read_content` on the write token (D25). */
  compress: boolean;
  /** Extract needs `files.archive` and `files.create` (§ Contract delta). */
  extract: boolean;
  operations: boolean;
  /** SPEC-0014 D10: copy next to the source needs `files.create`. */
  copy: boolean;
  /** SPEC-0014 D13: a pull needs `files.create`; following and cancelling it `files.archive`. */
  pull: boolean;
}

export function capabilitiesOf(
  readPerms: readonly FilePermission[],
  writePerms: readonly FilePermission[],
): FilesCapabilities {
  const write = new Set(writePerms);
  return {
    readContent: readPerms.includes("files.read_content"),
    create: write.has("files.create"),
    update: write.has("files.update"),
    delete: write.has("files.delete"),
    compress: write.has("files.archive") && write.has("files.read_content"),
    extract: write.has("files.archive") && write.has("files.create"),
    operations: write.has("files.archive"),
    copy: write.has("files.create"),
    pull: write.has("files.create"),
  };
}

/** SPEC-0006 D32/D55: while a restore runs every write is refused; reading stays. */
export function readOnlyCapabilities(caps: FilesCapabilities): FilesCapabilities {
  return {
    ...caps,
    create: false,
    update: false,
    delete: false,
    compress: false,
    extract: false,
    copy: false,
    pull: false,
  };
}

/** What a node returns to the editor without a limit of the panel (older panel or node). */
export const DEFAULT_EDITOR_MAX_BYTES = 4 * 1024 * 1024;

export interface FileContent {
  bytes: ArrayBuffer;
  /** The validator for `If-Match` (D35); null if the daemon sent none. */
  etag: string | null;
}

export interface WriteRequest {
  path: string;
  mode: "create" | "replace";
  body: Blob | string;
  ifMatch?: string;
  signal?: AbortSignal;
  onProgress?: UploadProgress;
}

/**
 * The generated types describe `application/octet-stream` bodies as `string`
 * (openapi-typescript); the Blob or string is passed to `fetch` unchanged.
 */
function octetStream(body: Blob | string): string {
  return body as string;
}

/** The daemon accepts at most this many items per move, delete or archive request. */
export const MAX_BATCH_ITEMS = 100;

/** The bounds of the look at what one deletion left (`FilesApi.remaining`). */
export const MAX_REMAINING_REQUESTS = 10;
export const MAX_REMAINING_PATHS = 50;

/**
 * Sends `items` in consecutive batches of at most 100 and joins the results in
 * request order. If the first request fails, the error is thrown; if a later one
 * fails, its items and all later ones get that error code, so the results of the
 * batches that ran are not lost.
 */
async function inBatches<I, R>(
  items: readonly I[],
  send: (batch: I[]) => Promise<R[]>,
  failed: (item: I, code: string) => R,
): Promise<R[]> {
  const results: R[] = [];
  for (let start = 0; start < items.length; start += MAX_BATCH_ITEMS) {
    const batch = items.slice(start, start + MAX_BATCH_ITEMS);
    try {
      results.push(...(await send(batch)));
    } catch (error) {
      if (start === 0) throw error;
      const code = isDaemonError(error) && error.code !== undefined ? error.code : "internal";
      results.push(...items.slice(start).map((item) => failed(item, code)));
      break;
    }
  }
  return results;
}

const FILE_API_PATH = /^\/api\/servers\/srv_[0-9a-z]{26}\/fs$/;

type FormEndpoint = "download" | "download-sessions" | "download-archive";

/** The same base URL rules `createDaemonClient` applies, for the download form action. */
function downloadAction(baseUrl: string, endpoint: FormEndpoint = "download"): string {
  const base = daemonFormAction(baseUrl, FILE_API_PATH);
  if (base === undefined) throw new Error("FilesApi: base_url is not a File API base URL");
  return `${base}/${endpoint}`;
}

export class FilesApi {
  readonly serverId: string;
  readonly capabilities: FilesCapabilities;
  readonly #read: FilesTokenSource;
  readonly #write: FilesTokenSource | undefined;
  readonly #issueDownloadToken: () => Promise<FilesToken>;

  /**
   * `issueDownloadToken` requests a new `files.read` token from the panel; every
   * download uses its own (D49), never the renewing token of `read`.
   */
  constructor(
    serverId: string,
    read: FilesTokenSource,
    write: FilesTokenSource | undefined,
    issueDownloadToken: () => Promise<FilesToken>,
  ) {
    this.serverId = serverId;
    this.#issueDownloadToken = issueDownloadToken;
    this.#read = read;
    this.#write = write;
    this.capabilities = capabilitiesOf(read.info?.perms ?? [], write?.info?.perms ?? []);
  }

  /**
   * Runs a call; after `token_expired`/`session_revoked` it gets one new token and
   * retries once. Every attempt has a client of its own: the node may have moved,
   * and a token goes only to the address it was issued for (TASK-0704).
   */
  async #call<T>(
    source: FilesTokenSource,
    run: (client: DaemonClient) => Promise<DaemonResult<T>>,
    fetch?: (request: Request) => Promise<Response>,
  ): Promise<T> {
    // A network failure against a node the browser cannot reach over TLS becomes
    // a NodeCertificateError (audit J-03), so the UI can say how to trust it.
    const attempt = () => {
      const credentials = source.credentials();
      const client = createDaemonClient({
        ...credentials,
        ...(fetch !== undefined ? { fetch } : {}),
      });
      return guardNodeRequest(credentials.baseUrl, () => run(client));
    };
    let result = await attempt().catch((error: unknown) => FilesApi.#explain(source, error));
    if (isTokenRenewable(result)) {
      await source.renew();
      result = await attempt();
    }
    return unwrapDaemon(result);
  }

  /**
   * TASK-0704: the node may have moved. A new token names its present address,
   * which this page may connect to only after a reload, and the hint says so.
   */
  static async #explain(source: FilesTokenSource, error: unknown): Promise<never> {
    if (!isNodeCertificateError(error)) throw error;
    const info = await source.renew().catch(() => undefined);
    const origin = info === undefined ? undefined : nodeTrustOrigin(info.baseUrl);
    if (origin === undefined || origin === error.origin) throw error;
    noteNewNodeOrigin(origin);
    throw new NodeCertificateError(origin);
  }

  #writer(): FilesTokenSource {
    if (this.#write === undefined) throw new Error("FilesApi: no write access");
    return this.#write;
  }

  /**
   * The most bytes one uploaded file may have, as the newest write token says
   * (undefined: no known limit). The daemon enforces its current limit anyway.
   */
  get uploadLimitBytes(): number | undefined {
    const limit = this.#write?.info?.uploadLimitMib;
    return limit === undefined ? undefined : limit * 1024 * 1024;
  }

  /** The largest file the editor opens and saves, as the newest read token says (TASK-0691). */
  get editorMaxBytes(): number {
    return this.#read.info?.editorMaxBytes ?? DEFAULT_EDITOR_MAX_BYTES;
  }

  #path() {
    return { server_id: this.serverId };
  }

  list(path: string, signal?: AbortSignal): Promise<EntryList> {
    return this.#call(this.#read, (client) =>
      client.GET("/api/servers/{server_id}/fs/entries", {
        params: { path: this.#path(), query: { path } },
        ...(signal !== undefined ? { signal } : {}),
      }),
    );
  }

  async readContent(path: string, signal?: AbortSignal): Promise<FileContent> {
    let etag: string | null = null;
    const bytes = await this.#call(this.#read, async (client) => {
      const result = await client.GET("/api/servers/{server_id}/fs/content", {
        params: { path: this.#path(), query: { path } },
        parseAs: "arrayBuffer",
        ...(signal !== undefined ? { signal } : {}),
      });
      etag = result.response.headers.get("ETag");
      return result;
    });
    return { bytes, etag };
  }

  async writeContent(request: WriteRequest): Promise<{ entry: FileEntry; etag: string | null }> {
    let etag: string | null = null;
    const entry = await this.#call(
      this.#writer(),
      async (client) => {
        const result = await client.PUT("/api/servers/{server_id}/fs/content", {
          params: {
            path: this.#path(),
            query: { path: request.path, mode: request.mode },
            ...(request.ifMatch !== undefined ? { header: { "If-Match": request.ifMatch } } : {}),
          },
          body: octetStream(request.body),
          bodySerializer: (body: unknown) => body as BodyInit,
          headers: { "Content-Type": "application/octet-stream" },
          ...(request.signal !== undefined ? { signal: request.signal } : {}),
        });
        etag = result.response.headers.get("ETag");
        return result;
      },
      request.onProgress !== undefined ? xhrFetch(request.onProgress) : undefined,
    );
    return { entry, etag };
  }

  /** Moves in requests of at most 100 items (the daemon's `maxItems`), results in order. */
  move(items: MoveItem[]): Promise<MoveResult[]> {
    const source = this.#writer();
    return inBatches(
      items,
      (batch) =>
        this.#call(source, (client) =>
          client.POST("/api/servers/{server_id}/fs/moves", {
            params: { path: this.#path() },
            body: { items: batch },
          }),
        ).then((value) => value.results),
      (item, error) => ({ ...item, error }),
    );
  }

  /** Deletes in requests of at most 100 paths (the daemon's `maxItems`), results in order. */
  remove(paths: string[]): Promise<DeleteResult[]> {
    const source = this.#writer();
    return inBatches(
      paths,
      (batch) =>
        this.#call(source, (client) =>
          client.POST("/api/servers/{server_id}/fs/deletions", {
            params: { path: this.#path() },
            body: { paths: batch },
          }),
        ).then((value) => value.results),
      (path, error) => ({ path, error, partial: false, deleted_entries: 0 }),
    );
  }

  /**
   * What a deletion left below each of `roots`, by listing them: the daemon only
   * counts entries. Files and the folders that cannot be looked into or are
   * empty are named, the folders above them are not. The bounds hold for all
   * roots together, and every root gets its first look before any gets a second
   * one; `complete` is false when a bound or a failed request may hide more.
   */
  async remaining(roots: readonly string[]): Promise<{ paths: string[]; complete: boolean }[]> {
    const results = roots.map(() => ({ paths: [] as string[], complete: true }));
    const folders = roots.map((folder, index) => ({ folder, result: results[index] }));
    let requests = 0;
    let found = 0;
    for (let next = folders.shift(); next !== undefined; next = folders.shift()) {
      const { folder, result } = next;
      if (result === undefined) continue;
      if (requests >= MAX_REMAINING_REQUESTS || found >= MAX_REMAINING_PATHS) {
        result.complete = false;
        continue;
      }
      requests += 1;
      const add = (path: string) => {
        if (found >= MAX_REMAINING_PATHS) {
          result.complete = false;
          return;
        }
        found += 1;
        result.paths.push(path);
      };
      let entries: FileEntry[];
      try {
        const listing = await this.list(folder);
        entries = listing.entries;
        if (listing.truncated) result.complete = false;
      } catch (error) {
        // A folder the egg protects is itself what was kept; one that is gone is not.
        if (isDaemonError(error, "file_denied")) add(folder);
        else if (!isDaemonError(error, "not_found")) result.complete = false;
        continue;
      }
      if (entries.length === 0) add(folder);
      for (const entry of entries) {
        const child = `${folder}/${entry.name}`;
        if (entry.type === "directory" && entry.addressable) {
          folders.push({ folder: child, result });
        } else add(child);
      }
    }
    return results;
  }

  createDirectory(path: string): Promise<FileEntry> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/directories", {
        params: { path: this.#path() },
        body: { path },
      }),
    );
  }

  changeMode(path: string, mode: string): Promise<FileEntry> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/modes", {
        params: { path: this.#path() },
        body: { path, mode },
      }),
    );
  }

  compress(paths: string[], destination: string, format: ArchiveFormat): Promise<FileOperation> {
    if (paths.length > MAX_BATCH_ITEMS) {
      return Promise.reject(new Error("FilesApi: at most 100 inputs per archive"));
    }
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/archives", {
        params: { path: this.#path() },
        body: { paths, destination, format },
      }),
    );
  }

  /**
   * `mode: "merge"` extracts into an existing folder (SPEC-0003 D58). It is sent
   * only then: absent means a new folder, which every daemon understands.
   */
  extract(path: string, destination: string, mode: ExtractionMode = "new"): Promise<FileOperation> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/extractions", {
        params: { path: this.#path() },
        body: { path, destination, ...(mode === "merge" ? { mode } : {}) },
      }),
    );
  }

  operations(): Promise<FileOperation[]> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.GET("/api/servers/{server_id}/fs/operations", { params: { path: this.#path() } }),
    ).then((value) => value.operations);
  }

  operation(operationId: string): Promise<FileOperation> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.GET("/api/servers/{server_id}/fs/operations/{operation_id}", {
        params: { path: { ...this.#path(), operation_id: operationId } },
      }),
    );
  }

  cancelOperation(operationId: string): Promise<FileOperation> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/operations/{operation_id}/cancel", {
        params: { path: { ...this.#path(), operation_id: operationId } },
      }),
    );
  }

  /** SPEC-0014 D10: copies a regular file next to itself ("<name> copy<.ext>"). */
  copy(path: string): Promise<CopyResult> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/copies", {
        params: { path: this.#path() },
        body: { path },
      }),
    );
  }

  /** SPEC-0014 D11: names only, below `root`; `truncated` when a bound stopped the walk. */
  search(root: string, query: string, signal?: AbortSignal): Promise<SearchResult> {
    return this.#call(this.#read, (client) =>
      client.GET("/api/servers/{server_id}/fs/search", {
        params: { path: this.#path(), query: { root, query } },
        ...(signal !== undefined ? { signal } : {}),
      }),
    );
  }

  /** SPEC-0014 D13: starts a pull from a URL; with `foreground` it waits at most 30 s. */
  pull(request: PullRequest): Promise<FileOperation> {
    const source = this.#writer();
    return this.#call(source, (client) =>
      client.POST("/api/servers/{server_id}/fs/pulls", {
        params: { path: this.#path() },
        body: request,
      }),
    );
  }

  async #downloadToken(): Promise<FilesToken> {
    const issued = await this.#issueDownloadToken();
    if (issued.access !== "read") throw new Error("FilesApi: download token has the wrong access");
    return issued;
  }

  /**
   * Downloads by a top-level form `POST` (D8, § 7.5) with a fresh `files.read`
   * token requested right before it (D49): the daemon accepts each download
   * token once, so a form re-submitted from session history fails. No claim
   * is made that the browser keeps no copy of the submitted form in its
   * history.
   *
   * SPEC-0014 D34, D61: with `resumable` the token is exchanged for a
   * download session (`createDownloadSession`, 303 to the session URL with
   * the `__Secure-halvo_dl` cookie), so the browser can resume the download
   * with Range requests for up to 10 minutes. A node on the previous contract
   * minor (`node_outdated`, D56) has no sessions: there the plain
   * `downloadFile` form is used.
   */
  async download(path: string, options: { resumable?: boolean } = {}): Promise<void> {
    const issued = await this.#downloadToken();
    const endpoint = options.resumable === true ? "download-sessions" : "download";
    postTokenForm(downloadAction(issued.base_url, endpoint), issued.token, [["path", path]]);
  }

  /**
   * SPEC-0014 D14, D47: several entries of `root` as one tar.gz stream, by a
   * top-level form `POST` with a fresh single-use token, `root` once and each
   * path (relative to `root`) once; at most 100 paths.
   */
  async downloadArchive(root: string, paths: readonly string[]): Promise<void> {
    if (paths.length === 0 || paths.length > MAX_BATCH_ITEMS) {
      throw new Error("FilesApi: an archive download takes 1 to 100 paths");
    }
    const issued = await this.#downloadToken();
    // A top-level form POST like every other download: the panel's CSP has no
    // frame-src for node origins, so a frame would be blocked (rv0137 H1), and a
    // session's Lax cookie is not sent to a cross-site frame (D61).
    postTokenForm(downloadAction(issued.base_url, "download-archive"), issued.token, [
      ["root", root],
      ...paths.map((path): [string, string] => ["paths", path]),
    ]);
  }
}
