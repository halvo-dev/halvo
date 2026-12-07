import { useCallback, useMemo, useRef } from "react";
import type { TerminalSink } from "@/features/console/terminal-view";
import type { ConnectionState } from "@/lib/ws";

/**
 * The terminal side of a console or install stream socket. Lines that arrive
 * before the terminal is ready are kept and written once it is.
 *
 * The daemon sends the backlog first on every new connection (SPEC-0001 § 6.3:
 * the last ≤ 500 console lines; SPEC-0014 D60: the whole install output), but
 * not again when a token refresh re-authenticates the same connection. So the
 * first `open` after `connecting` (a reconnect, or "Reconnect") clears the
 * terminal before the backlog arrives, and the content is never repeated
 * (audit WEB-09). Until then the old output stays readable.
 */
export function useTerminalStream() {
  const sinkRef = useRef<TerminalSink | undefined>(undefined);
  const pendingRef = useRef<string[]>([]);
  const newConnectionRef = useRef(false);

  const attach = useCallback((sink: TerminalSink | undefined) => {
    sinkRef.current = sink;
    if (sink !== undefined && pendingRef.current.length > 0) {
      sink.writeLines(pendingRef.current);
      pendingRef.current = [];
    }
  }, []);

  return useMemo(
    () => ({
      /** Pass to `TerminalView` as `onReady`. */
      attach,
      writeLines(lines: readonly string[]) {
        if (sinkRef.current !== undefined) sinkRef.current.writeLines(lines);
        else pendingRef.current.push(...lines);
      },
      /** Call with every connection state, before the messages of the connection. */
      onConnectionState(state: ConnectionState) {
        if (state.kind === "connecting") newConnectionRef.current = true;
        else if (state.kind === "open" && newConnectionRef.current) {
          newConnectionRef.current = false;
          pendingRef.current = [];
          sinkRef.current?.reset();
        }
      },
    }),
    [attach],
  );
}
