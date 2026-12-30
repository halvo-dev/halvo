import { useCallback, useEffect, useRef, useState } from "react";
import { FilesApi } from "@/features/files/files-api";
import { type FilesAccess, FilesTokenSource } from "@/features/files/files-token";
import { api, unwrap } from "@/lib/api";

export type FilesApiState =
  | { kind: "loading" }
  /**
   * `lost` is set when a token's background renewal failed for good after the
   * page opened. The API object stays, so open editors keep their buffer and
   * their unsaved-changes guard; writes are locked until `reconnect` succeeds.
   */
  | { kind: "ready"; api: FilesApi; lost?: unknown }
  /**
   * The read token could not be issued when the page opened (403, 404, 409 …).
   * It stays while `retry` asks again (`retrying`).
   */
  | { kind: "error"; error: unknown; retrying?: boolean };

/** One `POST …/files-token` of a server through the panel client. */
export function fetchToken(serverId: string) {
  return (access: FilesAccess) =>
    unwrap(
      api.POST("/api/client/servers/{server_id}/files-token", {
        params: { path: { server_id: serverId } },
        body: { access },
      }),
    );
}

export interface FilesApiHandle {
  state: FilesApiState;
  /** Starts over (new tokens, new API object); for the "cannot open" state. */
  retry: () => void;
  /** Renews the tokens of the open API in place after `lost`; open pages keep their state. */
  reconnect: () => Promise<void>;
}

/**
 * The File API of one server for the open page. A read token is required; a
 * write token is requested too and its 403 only means "read only" (§ 2.2).
 * Tokens stay inside their `FilesTokenSource` (S-13).
 */
export function useFilesApi(serverId: string): FilesApiHandle {
  const [state, setState] = useState<FilesApiState>({ kind: "loading" });
  const [generation, setGeneration] = useState(0);
  const sources = useRef<FilesTokenSource[]>([]);
  const again = useRef(false);

  useEffect(() => {
    void generation;
    let active = true;
    let ready = false;
    const retrying = again.current;
    again.current = false;
    setState((current) =>
      retrying && current.kind === "error" ? { ...current, retrying } : { kind: "loading" },
    );
    // After the page opened, a renewal that failed for good marks the API as lost.
    const onChange = (info: unknown, error?: unknown) => {
      if (!active || !ready || info !== undefined) return;
      const lost = error ?? new Error("files token lost");
      setState((current) => (current.kind === "ready" ? { ...current, lost } : current));
    };
    const read = new FilesTokenSource({
      access: "read",
      fetchToken: fetchToken(serverId),
      onChange,
    });
    const write = new FilesTokenSource({
      access: "write",
      fetchToken: fetchToken(serverId),
      onChange,
    });
    void (async () => {
      const [readResult, writeResult] = await Promise.allSettled([read.renew(), write.renew()]);
      if (!active) return;
      if (readResult.status === "rejected") {
        setState({ kind: "error", error: readResult.reason });
        return;
      }
      // 403: no write permission. Any other failure: the page still works read-only.
      const writable = writeResult.status === "fulfilled";
      if (!writable) write.dispose();
      sources.current = writable ? [read, write] : [read];
      ready = true;
      setState({
        kind: "ready",
        api: new FilesApi(serverId, read, writable ? write : undefined, () =>
          fetchToken(serverId)("read"),
        ),
      });
    })();
    return () => {
      active = false;
      sources.current = [];
      read.dispose();
      write.dispose();
    };
  }, [serverId, generation]);

  const retry = useCallback(() => {
    again.current = true;
    setGeneration((value) => value + 1);
  }, []);
  const reconnect = useCallback(async () => {
    const current = sources.current;
    try {
      await Promise.all(current.map((source) => source.renew()));
      if (sources.current !== current) return;
      setState((value) => (value.kind === "ready" ? { kind: "ready", api: value.api } : value));
    } catch (error) {
      if (sources.current !== current) return;
      setState((value) => (value.kind === "ready" ? { ...value, lost: error } : value));
    }
  }, []);
  return { state, retry, reconnect };
}
