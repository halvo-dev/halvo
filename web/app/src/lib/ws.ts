// The browser data path: one WebSocket per open console (05 §3, SPEC-0001 § WebSocket console).
// Message shapes come only from the generated WS types (@halvo/ws-types).
import {
  ClientCommandLineMaxBytes,
  ClientCommandLinePattern,
  type ClientMessage,
  type ServerFeatureDetectedFeature,
  ServerFeatureDetectedParamsUserCodePattern,
  ServerInstallOutputLinesMaxBytes,
  ServerInstallOutputLinesMaxItems,
  ServerInstallOutputLinesMinItems,
  type ServerInstallStateState,
  type ServerMessage,
  ServerPullProgressErrorTypePattern,
  ServerPullProgressOperationIdPattern,
  type ServerPullProgressState,
  type ServerStats,
  type ServerStatsDiskState,
  ServerStatsSampledAtPattern,
  type ServerStatusState,
} from "@halvo/ws-types";
import { nodeTrustOrigin, noteNodeSocketOpened } from "@/lib/node-trust";

/** What a data-path socket needs: the token and the socket URL (console or install stream). */
export interface SocketToken {
  token: string;
  socket_url: string;
}

/** The SPA refreshes the data-path token this long before it expires (SPEC-0001 § Limits). */
export const TOKEN_REFRESH_LEAD_MS = 2 * 60 * 1000;
/** Retry a failed token refresh after this delay while the connection is still open. */
export const TOKEN_REFRESH_RETRY_MS = 15_000;
export const RECONNECT_INITIAL_MS = 1_000;
export const RECONNECT_MAX_MS = 30_000;
/**
 * After this many connection attempts in a row that failed before the socket
 * opened, the node's origin is probed (audit J-03: a self-signed certificate
 * makes every attempt fail silently).
 */
export const PROBE_AFTER_FAILURES = 2;

/**
 * Close codes after which reconnecting cannot help: malformed message (4400),
 * authentication failed or token expired (4401), permission missing (4403),
 * server no longer on this node (4410), message too large (1009).
 */
const FINAL_CLOSE_CODES = new Set([4400, 4401, 4403, 4410, 1009]);

export type ConnectionState =
  | { kind: "connecting" }
  | { kind: "open" }
  /**
   * `cause` is the token request error when that, not the socket, failed;
   * `nodeAnswered`: the browser reaches the node over TLS, so its certificate
   * is not the reason.
   */
  | { kind: "reconnecting"; inMs: number; cause?: unknown; nodeAnswered?: true }
  /** No automatic reconnect: a final close code, or the token request failed for good. */
  | {
      kind: "closed";
      closeCode?: number;
      tokenError?: unknown;
      /** The node never answered over TLS: most likely its certificate is not trusted yet. */
      untrustedNode?: { origin: string };
    };

export type CommandProblem = "empty" | "too_long" | "control_characters" | "not_connected";

const commandPattern = new RegExp(ClientCommandLinePattern, "u");
const encoder = new TextEncoder();

/** Checks a console line against the contract limits before it is sent (no close for the user). */
export function validateCommandLine(
  line: string,
): Exclude<CommandProblem, "not_connected"> | undefined {
  if (line.length === 0) return "empty";
  if (encoder.encode(line).length > ClientCommandLineMaxBytes) return "too_long";
  if (!commandPattern.test(line)) return "control_characters";
  return undefined;
}

const STATUS_STATES: readonly ServerStatusState[] = ["offline", "starting", "running", "stopping"];
/** The egg feature ids of SPEC-0013 D10 (`EggFeature`); an unknown id is dropped. */
export const FEATURE_IDS: readonly ServerFeatureDetectedFeature[] = [
  "eula",
  "java_version",
  "gsl_token",
  "pid_limit",
  "steam_disk_space",
  "hytale_oauth",
];
const userCodePattern = new RegExp(ServerFeatureDetectedParamsUserCodePattern, "u");

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

const DISK_STATES: readonly ServerStatsDiskState[] = ["ok", "warning", "exceeded", "unknown"];
const PULL_STATES: readonly ServerPullProgressState[] = [
  "queued",
  "running",
  "cleaning",
  "succeeded",
  "failed",
  "canceled",
];
const INSTALL_STATES: readonly ServerInstallStateState[] = [
  "none",
  "running",
  "succeeded",
  "failed",
];
const sampledAtPattern = new RegExp(ServerStatsSampledAtPattern, "u");
const operationIdPattern = new RegExp(ServerPullProgressOperationIdPattern, "u");
const errorTypePattern = new RegExp(ServerPullProgressErrorTypePattern, "u");

/** A whole number in the contract's `[min, MAX_SAFE_INTEGER]` range. */
function isCount(value: unknown, min = 0): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= min;
}

/**
 * The optional counters of a stats frame (SPEC-0017, TASK-0590): an older
 * daemon sends none. Unusable ones cost only themselves, never the sample.
 */
function blockIoOf(value: unknown): Pick<ServerStats, "block_io"> {
  if (typeof value !== "object" || value === null) return {};
  const { read_bytes, write_bytes } = value as Record<string, unknown>;
  return isCount(read_bytes) && isCount(write_bytes)
    ? { block_io: { read_bytes, write_bytes } }
    : {};
}

/** Parses one daemon frame. Anything that does not match the generated types is dropped. */
export function parseServerMessage(data: unknown): ServerMessage | undefined {
  if (typeof data !== "string") return undefined;
  let value: unknown;
  try {
    value = JSON.parse(data);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null || !("type" in value)) return undefined;
  const message = value as Record<string, unknown>;
  switch (message.type) {
    case "auth_ok":
      return typeof message.expires_at === "string" && isStringArray(message.perms)
        ? {
            type: "auth_ok",
            expires_at: message.expires_at,
            perms: message.perms.filter((perm) => perm === "console.command"),
          }
        : undefined;
    case "status": {
      const state = STATUS_STATES.find((candidate) => candidate === message.state);
      return state === undefined ? undefined : { type: "status", state };
    }
    case "output":
      return isStringArray(message.lines) ? { type: "output", lines: message.lines } : undefined;
    case "notice":
      return (message.code === "output_dropped" || message.code === "output_throttled") &&
        typeof message.count === "number"
        ? { type: "notice", code: message.code, count: message.count }
        : undefined;
    case "feature_detected": {
      // SPEC-0013 D11, D34: only the id; it never carries the console line.
      const feature = FEATURE_IDS.find((candidate) => candidate === message.feature);
      if (feature === undefined) return undefined;
      // D35: the Hytale sign-in adds its code; anything but a plain code is
      // dropped, the feature itself stays detected.
      const userCode = (message.params as { user_code?: unknown } | null | undefined)?.user_code;
      return feature === "hytale_oauth" &&
        typeof userCode === "string" &&
        userCodePattern.test(userCode)
        ? { type: "feature_detected", feature, params: { user_code: userCode } }
        : { type: "feature_detected", feature };
    }
    case "stats": {
      // SPEC-0014 D57: one resource sample; anything out of range drops the frame.
      const disk = DISK_STATES.find((candidate) => candidate === message.disk_state);
      const counts = [
        message.cpu_usage_permille,
        message.memory_current_bytes,
        message.memory_max_bytes,
        message.network_rx_bytes,
        message.network_tx_bytes,
        message.disk_used_bytes,
      ];
      if (
        typeof message.sampled_at !== "string" ||
        !sampledAtPattern.test(message.sampled_at) ||
        disk === undefined ||
        !counts.every((count) => isCount(count))
      ) {
        return undefined;
      }
      return {
        type: "stats",
        sampled_at: message.sampled_at,
        cpu_usage_permille: message.cpu_usage_permille as number,
        memory_current_bytes: message.memory_current_bytes as number,
        memory_max_bytes: message.memory_max_bytes as number,
        network_rx_bytes: message.network_rx_bytes as number,
        network_tx_bytes: message.network_tx_bytes as number,
        disk_used_bytes: message.disk_used_bytes as number,
        disk_state: disk,
        ...blockIoOf(message.block_io),
      };
    }
    case "console_state":
      return message.state === "attached" || message.state === "detached"
        ? { type: "console_state", state: message.state }
        : undefined;
    case "pull_progress": {
      // SPEC-0014 D13: it carries no URL; only the operation's numbers and state.
      const state = PULL_STATES.find((candidate) => candidate === message.state);
      return state !== undefined &&
        typeof message.operation_id === "string" &&
        operationIdPattern.test(message.operation_id) &&
        isCount(message.received_bytes) &&
        isCount(message.total_bytes, -1) &&
        typeof message.error_type === "string" &&
        errorTypePattern.test(message.error_type)
        ? {
            type: "pull_progress",
            operation_id: message.operation_id,
            state,
            received_bytes: message.received_bytes,
            total_bytes: message.total_bytes,
            error_type: message.error_type,
          }
        : undefined;
    }
    case "install_state": {
      const state = INSTALL_STATES.find((candidate) => candidate === message.state);
      return state === undefined ? undefined : { type: "install_state", state };
    }
    case "install_output":
      // SPEC-0014 D60: text only; it is written to the terminal, never rendered as HTML.
      // The contract's bounds apply as for console output (review N3).
      return isStringArray(message.lines) &&
        message.lines.length >= ServerInstallOutputLinesMinItems &&
        message.lines.length <= ServerInstallOutputLinesMaxItems &&
        message.lines.every(
          (line) => encoder.encode(line).length <= ServerInstallOutputLinesMaxBytes,
        )
        ? { type: "install_output", lines: message.lines }
        : undefined;
    case "error":
      // The code is shown, never trusted for control flow beyond known values;
      // an unknown code from a newer daemon is displayed as is.
      return typeof message.code === "string" && typeof message.message === "string"
        ? ({ type: "error", code: message.code, message: message.message } as ServerMessage)
        : undefined;
    default:
      return undefined;
  }
}

interface SocketLike {
  readonly readyState: number;
  onopen: ((event: Event) => void) | null;
  onmessage: ((event: MessageEvent) => void) | null;
  onclose: ((event: CloseEvent) => void) | null;
  onerror: ((event: Event) => void) | null;
  send(data: string): void;
  close(code?: number, reason?: string): void;
}

export interface ConsoleSocketOptions {
  /** Requests a fresh data-path token. The token is never stored outside this connection (S-13). */
  fetchToken: () => Promise<SocketToken>;
  onMessage: (message: ServerMessage) => void;
  onStateChange: (state: ConnectionState) => void;
  /** Whether a token request error is final (e.g. 401/403/404); final errors stop reconnecting. */
  isFinalTokenError?: (error: unknown) => boolean;
  /**
   * Whether the browser reaches the node's HTTPS origin (see `probeNodeTrust`).
   * Without it a socket that never opens is retried with backoff for good.
   */
  probeNode?: (origin: string) => Promise<boolean>;
  createSocket?: (url: string) => SocketLike;
  now?: () => number;
}

const OPEN = 1;
/** What a browser reports for a connection that failed without a close frame. */
const ABNORMAL_CLOSE_CODE = 1006;

/**
 * Keeps one console connection alive: authenticates, refreshes the token on the
 * same connection 2 min before expiry (or changes to the address the new token
 * names), and reconnects with exponential backoff after a network close. Final
 * close codes end it.
 */
export class ConsoleSocket {
  readonly #options: ConsoleSocketOptions;
  readonly #createSocket: (url: string) => SocketLike;
  readonly #now: () => number;
  #socket: SocketLike | undefined;
  /** The address of `#socket`: only tokens issued for it are sent there. */
  #socketUrl = "";
  #refreshTimer: ReturnType<typeof setTimeout> | undefined;
  #reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  #attempt = 0;
  #failedBeforeOpen = 0;
  #nodeAnswered = false;
  #disposed = false;
  #canCommand = false;

  constructor(options: ConsoleSocketOptions) {
    this.#options = options;
    this.#createSocket = options.createSocket ?? ((url) => new WebSocket(url));
    this.#now = options.now ?? Date.now;
  }

  /** Whether the last `auth_ok` granted `console.command`. */
  get canCommand(): boolean {
    return this.#canCommand;
  }

  start(): void {
    this.#attempt = 0;
    this.#failedBeforeOpen = 0;
    this.#nodeAnswered = false;
    void this.#connect();
  }

  /** Validates and sends one console line. */
  sendCommand(line: string): CommandProblem | undefined {
    const problem = validateCommandLine(line);
    if (problem !== undefined) return problem;
    if (this.#socket?.readyState !== OPEN) return "not_connected";
    this.#send(this.#socket, { type: "command", line });
    return undefined;
  }

  dispose(): void {
    this.#disposed = true;
    this.#clearTimers();
    this.#dropSocket();
  }

  /** Closes the connection without hearing from it again. */
  #dropSocket(): void {
    const socket = this.#socket;
    this.#socket = undefined;
    if (socket === undefined) return;
    socket.onopen = null;
    socket.onmessage = null;
    socket.onclose = null;
    socket.onerror = null;
    socket.close(1000);
  }

  #clearTimers(): void {
    if (this.#refreshTimer !== undefined) clearTimeout(this.#refreshTimer);
    if (this.#reconnectTimer !== undefined) clearTimeout(this.#reconnectTimer);
    this.#refreshTimer = undefined;
    this.#reconnectTimer = undefined;
  }

  #send(socket: SocketLike, message: ClientMessage): void {
    socket.send(JSON.stringify(message));
  }

  #setState(state: ConnectionState): void {
    if (!this.#disposed) this.#options.onStateChange(state);
  }

  async #connect(): Promise<void> {
    this.#connecting();
    let token: SocketToken;
    try {
      token = await this.#options.fetchToken();
    } catch (error) {
      if (this.#disposed) return;
      if (this.#options.isFinalTokenError?.(error) === true) {
        this.#setState({ kind: "closed", tokenError: error });
      } else {
        this.#scheduleReconnect(error);
      }
      return;
    }
    if (!this.#disposed) this.#open(token);
  }

  #connecting(): void {
    this.#clearTimers();
    this.#canCommand = false;
    this.#setState({ kind: "connecting" });
  }

  #open(token: SocketToken): void {
    let socket: SocketLike;
    try {
      socket = this.#createSocket(token.socket_url);
    } catch {
      // WebKit and Firefox throw when the page's policy does not name the node,
      // which has moved since the page was loaded (TASK-0704).
      this.#failedToOpen(token.socket_url);
      return;
    }
    this.#socket = socket;
    this.#socketUrl = token.socket_url;
    let authToken: string | undefined = token.token;
    let opened = false;
    socket.onopen = () => {
      opened = true;
      noteNodeSocketOpened(token.socket_url);
      this.#failedBeforeOpen = 0;
      this.#nodeAnswered = false;
      if (authToken !== undefined) this.#send(socket, { type: "auth", token: authToken });
      // The token is not needed after the auth message; drop the reference.
      authToken = undefined;
      socket.onopen = null;
    };
    socket.onmessage = (event) => {
      const message = parseServerMessage(event.data);
      if (message === undefined) return;
      if (message.type === "auth_ok") {
        this.#attempt = 0;
        this.#canCommand = message.perms.includes("console.command");
        this.#scheduleRefresh(message.expires_at);
        this.#setState({ kind: "open" });
      }
      this.#options.onMessage(message);
    };
    const onClosed = (code: number) => {
      if (this.#socket !== socket) return;
      this.#socket = undefined;
      this.#clearTimers();
      this.#canCommand = false;
      if (this.#disposed) return;
      if (FINAL_CLOSE_CODES.has(code)) {
        this.#setState({ kind: "closed", closeCode: code });
        return;
      }
      if (opened) this.#scheduleReconnect();
      else this.#failedToOpen(token.socket_url);
    };
    socket.onclose = (event) => onClosed(event.code);
    socket.onerror = () => {
      // The close event that follows decides, but Chromium sends none for an
      // address the page's policy refuses. Before the open there is no other code.
      if (!opened) onClosed(ABNORMAL_CLOSE_CODE);
    };
  }

  #failedToOpen(socketUrl: string): void {
    this.#failedBeforeOpen += 1;
    if (this.#shouldProbe()) void this.#probeThenRetry(socketUrl);
    else this.#scheduleReconnect();
  }

  #shouldProbe(): boolean {
    return (
      this.#options.probeNode !== undefined &&
      !this.#nodeAnswered &&
      this.#failedBeforeOpen >= PROBE_AFTER_FAILURES
    );
  }

  async #probeThenRetry(socketUrl: string): Promise<void> {
    const origin = nodeTrustOrigin(socketUrl);
    const probe = this.#options.probeNode;
    if (origin === undefined || probe === undefined) {
      // A cleartext node has no certificate to blame; keep backing off.
      this.#nodeAnswered = true;
      this.#scheduleReconnect();
      return;
    }
    this.#setState({ kind: "connecting" });
    const reachable = await probe(origin).catch(() => false);
    if (this.#disposed) return;
    if (reachable) {
      this.#nodeAnswered = true;
      this.#scheduleReconnect();
      return;
    }
    this.#clearTimers();
    this.#setState({ kind: "closed", untrustedNode: { origin } });
  }

  #scheduleReconnect(cause?: unknown): void {
    const inMs = Math.min(RECONNECT_MAX_MS, RECONNECT_INITIAL_MS * 2 ** this.#attempt);
    this.#attempt += 1;
    this.#setState({
      kind: "reconnecting",
      inMs,
      ...(cause !== undefined && { cause }),
      ...(this.#nodeAnswered && { nodeAnswered: true }),
    });
    this.#reconnectTimer = setTimeout(() => {
      this.#reconnectTimer = undefined;
      void this.#connect();
    }, inMs);
  }

  #scheduleRefresh(expiresAt: string): void {
    if (this.#refreshTimer !== undefined) clearTimeout(this.#refreshTimer);
    const expiry = Date.parse(expiresAt);
    if (Number.isNaN(expiry)) return;
    const delay = Math.max(0, expiry - TOKEN_REFRESH_LEAD_MS - this.#now());
    this.#refreshTimer = setTimeout(() => {
      this.#refreshTimer = undefined;
      void this.#refresh();
    }, delay);
  }

  async #refresh(): Promise<void> {
    const socket = this.#socket;
    if (socket === undefined || this.#disposed) return;
    try {
      const token = await this.#options.fetchToken();
      // Only the same, still open connection is re-authenticated.
      if (this.#socket !== socket || socket.readyState !== OPEN) return;
      if (token.socket_url === this.#socketUrl) {
        this.#send(socket, { type: "auth", token: token.token });
        return;
      }
      // The node has moved (TASK-0704): the old address gets nothing any more.
      this.#dropSocket();
      this.#connecting();
      this.#open(token);
    } catch (error) {
      if (this.#disposed || this.#socket !== socket) return;
      if (this.#options.isFinalTokenError?.(error) === true) return;
      this.#refreshTimer = setTimeout(() => {
        this.#refreshTimer = undefined;
        void this.#refresh();
      }, TOKEN_REFRESH_RETRY_MS);
    }
  }
}
