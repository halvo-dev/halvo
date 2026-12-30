// Files tokens in the browser (SPEC-0003 § 2.5, § 7.11, S-13): one source per
// (server, access). The token lives only in a private field of the source, never
// in React state, the query cache, storage or a URL; only its non-secret
// metadata (perms, base URL, expiry) leaves it.
import type { components } from "@halvo/api-client";
import { ApiError } from "@/lib/api";

export type FilesToken = components["schemas"]["FilesToken"];
export type FilesAccess = components["schemas"]["FilesAccess"];
export type FilePermission = components["schemas"]["FilePermission"];

/** The SPA renews a files token this long before it expires (§ 2.5; see renewDelay). */
export const FILES_TOKEN_RENEW_LEAD_MS = 2 * 60 * 1000;
/** A failed background renewal is retried after this delay while the token is still valid. */
export const FILES_TOKEN_RETRY_MS = 15_000;
/**
 * Background renewals are never closer together than this, even for a token
 * that looks expired on arrival (a browser clock ahead of the panel's).
 */
export const FILES_TOKEN_MIN_RENEW_MS = 5_000;

/**
 * Delay until the background renewal of a token that expires in `remainingMs`:
 * 2 min before expiry (§ 2.5), or halfway through for a token that lives
 * shorter than that (access: read tokens live 60 s, D49), but never sooner
 * than FILES_TOKEN_MIN_RENEW_MS.
 */
export function renewDelay(remainingMs: number): number {
  return Math.max(
    remainingMs - FILES_TOKEN_RENEW_LEAD_MS,
    remainingMs / 2,
    FILES_TOKEN_MIN_RENEW_MS,
  );
}

/** The non-secret part of a files token. */
export interface FilesTokenInfo {
  access: FilesAccess;
  perms: readonly FilePermission[];
  baseUrl: string;
  expiresAt: number;
  /** The node's limit per uploaded file (TASK-0588 AC-03); undefined when it sets or reports none. */
  uploadLimitMib?: number;
  /** The largest file the node returns to the editor (TASK-0691); undefined for an older panel or node. */
  editorMaxBytes?: number;
}

export interface FilesTokenSourceOptions {
  access: FilesAccess;
  /** One `POST …/files-token` through the panel client. */
  fetchToken: (access: FilesAccess) => Promise<FilesToken>;
  /** Called after every successful issue or renewal, and when renewal failed for good. */
  onChange?: (info: FilesTokenInfo | undefined, error?: unknown) => void;
  now?: () => number;
}

/** 401 (session gone, the panel client redirects), 403 and 404 end the source. */
function isFinal(error: unknown): boolean {
  return error instanceof ApiError && [401, 403, 404].includes(error.status);
}

export class FilesTokenSource {
  readonly access: FilesAccess;
  readonly #options: FilesTokenSourceOptions;
  readonly #now: () => number;
  #token: string | undefined;
  #info: FilesTokenInfo | undefined;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #inflight: Promise<FilesTokenInfo> | undefined;
  #disposed = false;

  constructor(options: FilesTokenSourceOptions) {
    this.access = options.access;
    this.#options = options;
    this.#now = options.now ?? Date.now;
  }

  get info(): FilesTokenInfo | undefined {
    return this.#info;
  }

  /** The current token for exactly one request header or form field. */
  token(): string {
    if (this.#token === undefined) throw new Error("FilesTokenSource: no token");
    return this.#token;
  }

  /**
   * The current token with the address it was issued for. A token goes to no other
   * address: the node may have moved since the token before it (TASK-0704).
   */
  credentials(): { token: string; baseUrl: string } {
    if (this.#info === undefined) throw new Error("FilesTokenSource: no token");
    return { token: this.token(), baseUrl: this.#info.baseUrl };
  }

  /** Requests a new token; concurrent callers share one request. */
  renew(): Promise<FilesTokenInfo> {
    if (this.#inflight !== undefined) return this.#inflight;
    const request = this.#issue().finally(() => {
      if (this.#inflight === request) this.#inflight = undefined;
    });
    this.#inflight = request;
    return request;
  }

  /** A token that is valid for at least `marginMs` more (renews first if not). */
  async fresh(marginMs = 5_000): Promise<string> {
    if (this.#token === undefined || (this.#info?.expiresAt ?? 0) - this.#now() <= marginMs) {
      await this.renew();
    }
    return this.token();
  }

  dispose(): void {
    this.#disposed = true;
    this.#clearTimer();
    this.#token = undefined;
    this.#info = undefined;
  }

  async #issue(): Promise<FilesTokenInfo> {
    const issued = await this.#options.fetchToken(this.access);
    if (this.#disposed) throw new Error("FilesTokenSource: disposed");
    this.#token = issued.token;
    const expiresAt = Date.parse(issued.expires_at);
    const info: FilesTokenInfo = {
      access: issued.access,
      perms: issued.perms,
      baseUrl: issued.base_url,
      expiresAt: Number.isNaN(expiresAt) ? this.#now() : expiresAt,
      // Zero means "no limit of its own", like an absent value from an older panel.
      ...(issued.upload_limit_mib !== undefined && issued.upload_limit_mib > 0
        ? { uploadLimitMib: issued.upload_limit_mib }
        : {}),
      ...(issued.editor_max_bytes !== undefined ? { editorMaxBytes: issued.editor_max_bytes } : {}),
    };
    this.#info = info;
    this.#schedule(renewDelay(info.expiresAt - this.#now()));
    this.#options.onChange?.(info);
    return info;
  }

  #clearTimer(): void {
    if (this.#timer !== undefined) clearTimeout(this.#timer);
    this.#timer = undefined;
  }

  #schedule(delayMs: number): void {
    this.#clearTimer();
    this.#timer = setTimeout(() => {
      this.#timer = undefined;
      this.renew().catch((error: unknown) => {
        if (this.#disposed) return;
        const stillValid = (this.#info?.expiresAt ?? 0) - this.#now() > FILES_TOKEN_RETRY_MS;
        if (!isFinal(error) && stillValid) {
          this.#schedule(FILES_TOKEN_RETRY_MS);
          return;
        }
        this.#token = undefined;
        this.#info = undefined;
        this.#options.onChange?.(undefined, error);
      });
    }, delayMs);
  }
}
