// The process state the open console reports. It is earlier than the panel's
// own read of the server, so the header's one state pill follows it while the
// console is connected. It stays out of the query cache: power rules, notices
// and polling keep deciding on what the panel says.
import type { ServerStatusState } from "@halvo/ws-types";
import { createContext, useContext, useEffect } from "react";
import type { Server } from "@/lib/api";

export type ReportLiveState = (state: ServerStatusState | undefined) => void;

/** Set by the server frame; without one (tests of a single part) it does nothing. */
export const LiveStateContext = createContext<ReportLiveState>(() => undefined);

/**
 * For the owner of the console connection, which hands every status frame to
 * the context: the state is dropped when the connection is lost (the next one
 * reports it again) and when the console leaves the page.
 */
export function useDropLiveState(connected: boolean): void {
  const report = useContext(LiveStateContext);
  useEffect(() => {
    if (!connected) report(undefined);
  }, [connected, report]);
  useEffect(() => () => report(undefined), [report]);
}

/**
 * The server as the header shows it. What only the panel knows (the node does
 * not answer, setup, installation, suspension, a transfer) keeps its word.
 */
export function withLiveState(server: Server, live: ServerStatusState | undefined): Server {
  if (
    live === undefined ||
    live === server.runtime_state ||
    !server.node_online ||
    server.provisioning !== "ready" ||
    server.install_state === "pending" ||
    server.install_state === "running" ||
    server.suspended === true ||
    server.transferring === true
  ) {
    return server;
  }
  return { ...server, runtime_state: live };
}
