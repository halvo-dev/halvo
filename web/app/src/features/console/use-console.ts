import type {
  ServerConsoleStateState,
  ServerFeatureDetectedFeature,
  ServerNoticeCode,
  ServerStats,
  ServerStatusState,
} from "@halvo/ws-types";
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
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

/** Ring buffer limit: one sample every second for 60 minutes (SPEC-0017 D7). */
const MAX_SAMPLES = 3_600;
/** The daemon closes with this after a permission is missing for a fatal action. */
const PERMISSION_CLOSE_CODE = 4403;

/**
 * SPEC-0013 D35: a sign-in code is offered this long, like the daemon's replay.
 * It counts from the arrival, because the event does not say when the daemon
 * detected the code: a replayed code can be offered up to twice as long. Hytale
 * itself refuses an expired code.
 */
const USER_CODE_LIFETIME_MS = 15 * 60 * 1000;

/** A hidden notice: until the next start, or only until the next code (D35). */
interface Dismissed {
  feature: ServerFeatureDetectedFeature;
  untilNextCode: boolean;
}

const EMPTY_SAMPLES: readonly StatsSample[] = [];

function createStatsStore() {
  let samples = EMPTY_SAMPLES;
  const listeners = new Set<() => void>();
  return {
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    snapshot: () => samples,
    update(next: readonly StatsSample[]) {
      if (next === samples) return;
      samples = next;
      for (const listener of listeners) listener();
    },
  };
}

export type ConsoleStats = ReturnType<typeof createStatsStore>;

/** Only the meters and CPU profile subscribe; a sample never renders the terminal. */
export function useConsoleStats(stats: ConsoleStats | undefined) {
  return useSyncExternalStore(
    stats?.subscribe ?? noStatsSubscription,
    stats?.snapshot ?? emptyStats,
  );
}

const noStatsSubscription = () => () => {};
const emptyStats = () => EMPTY_SAMPLES;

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
  const [stats] = useState(createStatsStore);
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
  const [dismissed, setDismissed] = useState<readonly Dismissed[]>([]);
  // SPEC-0013 D35: the latest Hytale sign-in code, in memory only (S-13). It
  // lives and goes with its feature; a new code shows a notice again that was
  // hidden until the next code.
  const [userCode, setUserCode] = useState<string | undefined>(undefined);
  const lastUserCodeRef = useRef<string | undefined>(undefined);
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
      setEvents((previous) => {
        // A chatty server repeats the same notice; one line with the sum keeps
        // the output's height, a line each would squeeze it.
        const last = previous.at(-1);
        if (event.kind === "notice" && last?.kind === "notice" && last.code === event.code) {
          return [...previous.slice(0, -1), { ...last, count: last.count + event.count }];
        }
        return [...previous, event].slice(-MAX_EVENTS);
      });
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
          setUserCode(undefined);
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
              setUserCode(undefined);
              setDismissed([]);
            }
            break;
          case "feature_detected": {
            const feature = message.feature;
            const code = message.params?.user_code;
            if (code !== undefined) {
              setUserCode(code);
              if (code !== lastUserCodeRef.current) {
                lastUserCodeRef.current = code;
                setDismissed((previous) => previous.filter((hidden) => !hidden.untilNextCode));
              }
            }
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
            stats.update(
              appendSample(stats.snapshot(), { ...sample, at }, windowRef.current).slice(
                -MAX_SAMPLES,
              ),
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
  }, [serverId, generation, refreshServerAccess, stats, stream]);

  const sendCommand = useCallback((line: string): CommandProblem | undefined => {
    const socket = socketRef.current;
    if (socket === undefined) return "not_connected";
    return socket.sendCommand(line);
  }, []);

  const reconnect = useCallback(() => setGeneration((value) => value + 1), []);
  const dismissFeature = useCallback(
    (feature: ServerFeatureDetectedFeature, untilNextCode = false) => {
      setDismissed((previous) => [
        ...previous.filter((hidden) => hidden.feature !== feature),
        { feature, untilNextCode },
      ]);
    },
    [],
  );
  useEffect(() => {
    if (userCode === undefined) return;
    const timer = setTimeout(() => {
      setUserCode(undefined);
      setFeatures((previous) => previous.filter((feature) => feature !== "hytale_oauth"));
    }, USER_CODE_LIFETIME_MS);
    return () => clearTimeout(timer);
  }, [userCode]);
  const detected = features.filter(
    (feature) => !dismissed.some((hidden) => hidden.feature === feature),
  );

  // A shorter graph period drops the older samples at once.
  useEffect(() => {
    const previous = stats.snapshot();
    const trimmed = trimToWindow(previous, windowMs);
    if (trimmed.length !== previous.length) stats.update(trimmed);
  }, [stats, windowMs]);

  return {
    connection,
    state,
    events,
    canCommand,
    sendCommand,
    reconnect,
    attachTerminal: stream.attach,
    features: detected,
    userCode,
    dismissFeature,
    attach,
    stats,
    windowMs,
  };
}
