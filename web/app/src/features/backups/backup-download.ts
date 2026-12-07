// The download flow of one backup (SPEC-0006 D37, D57, D82): post a grant,
// poll it while the node prepares, then submit a hidden form POST with the
// grant's token to the daemon. The token never enters React state, the query
// cache, storage or a URL (S-13, web/app README "Secrets in the browser"): it
// lives in a ref from the ready answer until the form is submitted or the
// grant expires. A grant is usable only while now < expires_at.
import { useLingui } from "@lingui/react/macro";
import { useEffect, useRef, useState } from "react";
import {
  type BackupDownloadGrant,
  errorCode,
  isGrantUsable,
} from "@/features/backups/backup-model";
import { api, unwrap } from "@/lib/api";
import { daemonFormAction, postTokenForm } from "@/lib/download";
import { failureText } from "@/lib/form-errors";
import { problemMessage } from "@/lib/problem-messages";

export const DOWNLOAD_POLL_MS = 1_000;

export type DownloadState =
  | { kind: "idle" }
  | { kind: "preparing" }
  | { kind: "ready"; expiresAt: string }
  | { kind: "started" }
  | { kind: "expired" }
  | { kind: "failed"; message: string };

export function useBackupDownload(
  serverId: string,
  backupId: string,
  submit: (action: string, token: string) => void = postTokenForm,
) {
  const { t, i18n } = useLingui();
  const [state, setState] = useState<DownloadState>({ kind: "idle" });
  const secret = useRef<{ action: string; token: string; expiresAt: number } | undefined>(
    undefined,
  );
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
    secret.current = { action, token: grant.token, expiresAt: Date.parse(grant.expires_at) };
    setState({ kind: "ready", expiresAt: grant.expires_at });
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
    setState({ kind: "preparing" });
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
    setState({ kind: "started" });
  }

  return { state, prepare, save };
}
