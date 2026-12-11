import type {
  ServerConsoleStateState,
  ServerFeatureDetectedFeature,
  ServerNoticeCode,
  ServerStats,
  ServerStatusState,
} from "@halvo/ws-types";
import { useCallback, useEffect, useRef, useState } from "react";
import { appendSample, periodMs, trimToWindow } from "@/components/charts/chart-model";
import { useTerminalStream } from "@/features/console/use-terminal-stream";
import { useRefreshServerAccess } from "@/features/servers/server-access-refresh";
import { ApiError, api, unwrap } from "@/lib/api";
import { probeNodeTrust } from "@/lib/node-trust";
import { type CommandProblem, type ConnectionState, ConsoleSocket } from "@/lib/ws";

/** A notice or error frame, shown as text outside the terminal (never as HTML). */
export type ConsoleEvent =
  | { id: number; kind: "notice"; code: ServerNoticeCode; count: number }
  | { id: number; kind: "error"; code: string };

const MAX_EVENTS = 50;

/** One `stats` frame with its parsed sample time (SPEC-0014 D57). */
export type StatsSample = Omit<ServerStats, "type"> & { at: number };

/** Ring buffer limit: one sample every 10 s for 60 minutes, plus a margin. */
const MAX_SAMPLES = 400;
/** The daemon closes with this after a permission is missing for a fatal action. */
const PERMISSION_CLOSE_CODE = 4403;

function isFinalTokenError(error: unknown): boolean {
  // 401: the session is gone (the global handler redirects); 403/404: no access.
  return error instanceof ApiError && [401, 403, 404].includes(error.status);
}

/**
 * One console connection for the open server page (05 §3). The data-path token
 * is requested for every (re)connect and lives only inside the connection: not
 * in React state, the query cache, storage or URLs (S-13).
 */
export function useConsole(
  serverId: string,
  options: {
    /** SPEC-0014 D57: the window of the stats ring buffer (graph_period_minutes). */
    graphPeriodMinutes?: number;
    /**
     * TASK-0473: called with every `status` frame as it arrives, before React
     * batches the state (a crash and its automatic restart can render as one).
     */
    onStatus?: (state: ServerStatusState) => void;
  } = {},
) {
  const windowMs = periodMs(options.graphPeriodMinutes ?? 10);
  const windowRef = useRef(windowMs);
  windowRef.current = windowMs;
  const onStatusRef = useRef(options.onStatus);
  onStatusRef.current = options.onStatus;
  // SPEC-0014 D2: the daemon's attach state; undefined until it reported one.
  const [attach, setAttach] = useState<ServerConsoleStateState | undefined>(undefined);
  // SPEC-0014 D22, D57: the samples of the graph period, in memory only.
  const [samples, setSamples] = useState<StatsSample[]>([]);
  const [connection, setConnection] = useState<ConnectionState>({ kind: "connecting" });
  const [state, setState] = useState<ServerStatusState | undefined>(undefined);
  const [events, setEvents] = useState<ConsoleEvent[]>([]);
  // SPEC-0013 D11, D34: the egg features detected for the current start, in
  // order. The daemon sends each one live and the whole set again to every new
  // subscriber after the backlog, so every new connection starts empty (the
  // server may have restarted while the socket was down, and a notice of an
  // old start must never offer an action); a new start (status `starting`)
  // clears them too, as on the daemon. Dismissed ones stay hidden for the same
  // start: they are forgotten when a reconnect finds another server state.
  const [features, setFeatures] = useState<ServerFeatureDetectedFeature[]>([]);
  const [dismissed, setDismissed] = useState<ServerFeatureDetectedFeature[]>([]);
  const [canCommand, setCanCommand] = useState(false);
  const [generation, setGeneration] = useState(0);
  const socketRef = useRef<ConsoleSocket | undefined>(undefined);
  const stream = useTerminalStream();
  const nextEventId = useRef(0);
  const lastStateRef = useRef<ServerStatusState | undefined>(undefined);
  const resubscribedRef = useRef(false);
  const refreshServerAccess = useRefreshServerAccess();

  useEffect(() => {
    // `generation` restarts the connection after "Reconnect".
    void generation;
    // A revocation (SPEC-0005 D19, SPEC-0003 D42) ends the session with
    // `session_revoked` and close 4401, a missing permission with close 4403:
    // the grants changed, so the server's permissions are refetched (D43) and
    // revoked actions disappear. Reconnecting stays the user's choice (S-03).
    let revoked = false;
    const pushEvent = (make: (id: number) => ConsoleEvent) => {
      nextEventId.current += 1;
      const event = make(nextEventId.current);
      setEvents((previous) => [...previous, event].slice(-MAX_EVENTS));
    };
    const socket = new ConsoleSocket({
      fetchToken: () =>
        unwrap(
          api.POST("/api/client/servers/{server_id}/console-token", {
            params: { path: { server_id: serverId } },
          }),
        ),
      isFinalTokenError,
      probeNode: probeNodeTrust,
      onStateChange: (next) => {
        if (next.kind === "closed" && (revoked || next.closeCode === PERMISSION_CLOSE_CODE)) {
          refreshServerAccess(serverId);
        }
        stream.onConnectionState(next);
        setConnection(next);
        if (next.kind !== "open") setCanCommand(false);
        if (next.kind === "connecting") {
          setFeatures([]);
          resubscribedRef.current = true;
        }
      },
      onMessage: (message) => {
        switch (message.type) {
          case "auth_ok":
            setCanCommand(message.perms.includes("console.command"));
            break;
          case "status":
            onStatusRef.current?.(message.state);
            setState(message.state);
            if (resubscribedRef.current) {
              resubscribedRef.current = false;
              const last = lastStateRef.current;
              if (last !== undefined && last !== message.state) setDismissed([]);
            }
            lastStateRef.current = message.state;
            if (message.state === "starting") {
              setFeatures([]);
              setDismissed([]);
            }
            break;
          case "feature_detected": {
            const feature = message.feature;
            setFeatures((previous) =>
              previous.includes(feature) ? previous : [...previous, feature],
            );
            break;
          }
          case "output":
            stream.writeLines(message.lines);
            break;
          case "notice":
            pushEvent((id) => ({ id, kind: "notice", code: message.code, count: message.count }));
            break;
          case "stats": {
            const at = Date.parse(message.sampled_at);
            if (Number.isNaN(at)) break;
            const { type: _type, ...sample } = message;
            setSamples((previous) =>
              appendSample(previous, { ...sample, at }, windowRef.current).slice(-MAX_SAMPLES),
            );
            break;
          }
          case "console_state":
            setAttach(message.state);
            break;
          case "pull_progress":
            // SPEC-0014 D13: the file manager follows pulls through the
            // operations endpoint (it has no console socket); nothing to do here.
            break;
          case "error":
            if (message.code === "session_revoked") revoked = true;
            pushEvent((id) => ({ id, kind: "error", code: message.code }));
            break;
        }
      },
    });
    socketRef.current = socket;
    socket.start();
    return () => {
      socket.dispose();
      socketRef.current = undefined;
    };
  }, [serverId, generation, refreshServerAccess, stream]);

  const sendCommand = useCallback((line: string): CommandProblem | undefined => {
    const socket = socketRef.current;
    if (socket === undefined) return "not_connected";
    return socket.sendCommand(line);
  }, []);

  const reconnect = useCallback(() => setGeneration((value) => value + 1), []);
  const dismissFeature = useCallback((feature: ServerFeatureDetectedFeature) => {
    setDismissed((previous) => (previous.includes(feature) ? previous : [...previous, feature]));
  }, []);
  const detected = features.filter((feature) => !dismissed.includes(feature));

  // A shorter graph period drops the older samples at once.
  useEffect(() => {
    setSamples((previous) => {
      const trimmed = trimToWindow(previous, windowMs);
      return trimmed.length === previous.length ? previous : trimmed;
    });
  }, [windowMs]);

  return {
    connection,
    state,
    events,
    canCommand,
    sendCommand,
    reconnect,
    attachTerminal: stream.attach,
    features: detected,
    dismissFeature,
    attach,
    samples,
    windowMs,
  };
}
