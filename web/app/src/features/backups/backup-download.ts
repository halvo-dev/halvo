// The download flow of one backup (SPEC-0006 D37, D57, D82): post a grant,
// poll it while the node prepares, then submit a hidden form POST with the
// grant's token to the daemon. The token never enters React state, the query
// cache, storage or a URL (S-13, web/app README "Secrets in the browser"): it
// lives in a ref from the ready answer until the form is submitted or the
// grant expires. A grant is usable only while now < expires_at.
// TASK-0589 (D124): the panel may prepare an export first; then the grant
// carries the bytes written so far, the size and the SHA-256 of the file, and
// the browser can resume it. A panel without exports leaves these fields out.
import { useLingui } from "@lingui/react/macro";
import { useEffect, useRef, useState } from "react";
import {
  type BackupDownloadGrant,
  errorCode,
  isGrantUsable,
} from "@/features/backups/backup-model";
import { ApiError, api, unwrap } from "@/lib/api";
import { daemonFormAction, postTokenForm } from "@/lib/download";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";

export const DOWNLOAD_POLL_MS = 1_000;

/** What the panel says about the file; absent members are not known. */
export interface DownloadFile {
  /** Whether an interrupted download can be continued instead of started again. */
  resumable: boolean;
  bytes: number | undefined;
  sha256: string | undefined;
}

export type DownloadState =
  | { kind: "idle" }
  | {
      kind: "preparing";
      /** Bytes of the export written so far. */
      written: number | undefined;
      /** Once the panel has named the download: without that there is nothing to cancel. */
      cancelable: boolean;
      cancelError?: string;
    }
  | { kind: "ready"; expiresAt: string; file: DownloadFile }
  | { kind: "started"; file: DownloadFile }
  /** `onNode`: the panel ended the preparation; false: only this page stopped waiting. */
  | { kind: "canceled"; onNode: boolean }
  | { kind: "expired" }
  | { kind: "failed"; message: string };

export function useBackupDownload(
  serverId: string,
  backupId: string,
  submit: (action: string, token: string) => void = postTokenForm,
) {
  const { t, i18n } = useLingui();
  const [state, setState] = useState<DownloadState>({ kind: "idle" });
  const secret = useRef<
    { action: string; token: string; expiresAt: number; file: DownloadFile } | undefined
  >(undefined);
  const downloadId = useRef<string | undefined>(undefined);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const generation = useRef(0);

  const clearTimer = () => {
    if (timer.current !== undefined) clearTimeout(timer.current);
    timer.current = undefined;
  };

  useEffect(
    () => () => {
      generation.current += 1;
      if (timer.current !== undefined) clearTimeout(timer.current);
      secret.current = undefined;
    },
    [],
  );

  function settle(grant: BackupDownloadGrant, run: number) {
    if (run !== generation.current) return;
    if (grant.state === "preparing") {
      downloadId.current = grant.download_id;
      setState((current) => ({
        kind: "preparing",
        written: grant.progress_bytes,
        cancelable: true,
        ...(current.kind === "preparing" && current.cancelError !== undefined
          ? { cancelError: current.cancelError }
          : {}),
      }));
      timer.current = setTimeout(() => void poll(grant.download_id, run), DOWNLOAD_POLL_MS);
      return;
    }
    if (grant.state === "failed") {
      const code = errorCode(grant.error_type);
      setState({
        kind: "failed",
        message:
          code !== undefined
            ? problemMessage(i18n, code)
            : t`The node could not prepare the download.`,
      });
      return;
    }
    const action = grant.url !== null ? daemonFormAction(grant.url) : undefined;
    if (!isGrantUsable(grant, Date.now()) || grant.token === null || action === undefined) {
      setState({ kind: "expired" });
      return;
    }
    const file: DownloadFile = {
      resumable: grant.resumable === true,
      bytes: grant.size_bytes,
      sha256: grant.sha256,
    };
    secret.current = { action, token: grant.token, expiresAt: Date.parse(grant.expires_at), file };
    setState({ kind: "ready", expiresAt: grant.expires_at, file });
    // D82: the token dies at expires_at; drop it then and offer a new grant.
    timer.current = setTimeout(
      () => {
        if (run !== generation.current) return;
        secret.current = undefined;
        setState({ kind: "expired" });
      },
      Math.max(0, Date.parse(grant.expires_at) - Date.now()),
    );
  }

  async function poll(downloadId: string, run: number) {
    try {
      const grant = await unwrap(
        api.GET("/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}", {
          params: { path: { server_id: serverId, backup_id: backupId, download_id: downloadId } },
        }),
      );
      settle(grant, run);
    } catch (error) {
      if (run !== generation.current) return;
      setState({
        kind: "failed",
        message: failureText(i18n, error, t`The download could not be checked. Try again.`),
      });
    }
  }

  async function prepare() {
    generation.current += 1;
    const run = generation.current;
    clearTimer();
    secret.current = undefined;
    downloadId.current = undefined;
    setState({ kind: "preparing", written: undefined, cancelable: false });
    try {
      const grant = await unwrap(
        api.POST("/api/client/servers/{server_id}/backups/{backup_id}/download", {
          params: { path: { server_id: serverId, backup_id: backupId } },
        }),
      );
      settle(grant, run);
    } catch (error) {
      if (run !== generation.current) return;
      setState({
        kind: "failed",
        message: failureText(i18n, error, t`The download could not be prepared. Try again.`),
      });
    }
  }

  function save() {
    const held = secret.current;
    secret.current = undefined;
    clearTimer();
    // D82: a sleeping tab may skip the expiry timer; check the clock itself.
    if (held === undefined || Date.now() >= held.expiresAt) {
      setState({ kind: "expired" });
      return;
    }
    submit(held.action, held.token);
    setState({ kind: "started", file: held.file });
  }

  /**
   * Ends the preparation. A panel that cannot do that yet answers 501: the page
   * stops waiting then and says that the node goes on; the unused link expires.
   */
  async function cancel() {
    const id = downloadId.current;
    const run = generation.current;
    if (id === undefined) return;
    let onNode = true;
    try {
      await unwrap(
        api.DELETE("/api/client/servers/{server_id}/backups/{backup_id}/downloads/{download_id}", {
          params: { path: { server_id: serverId, backup_id: backupId, download_id: id } },
        }),
      );
    } catch (error) {
      if (run !== generation.current) return;
      const code = error instanceof ApiError ? error.code : undefined;
      if (code === "not_implemented") onNode = false;
      else if (code !== "not_found") {
        const cancelError = failureText(
          i18n,
          error,
          t`The preparation could not be canceled. Try again.`,
        );
        setState((current) =>
          current.kind === "preparing" ? { ...current, cancelError } : current,
        );
        return;
      }
    }
    // The file can have become ready or a new grant asked for in the meantime.
    if (run !== generation.current) return;
    generation.current += 1;
    clearTimer();
    secret.current = undefined;
    downloadId.current = undefined;
    setState({ kind: "canceled", onNode });
  }

  return { state, prepare, save, cancel };
}
