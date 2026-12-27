// The transfer section of the admin server page (SPEC-0011 AC-07; P-SRV-07,
// P-SRV-04): the current or latest transfer with its progress, cancel before
// `committing` (D9; disabled with the reason afterwards), revert in
// `commit_failed` (D24, D37), and the start dialog. Polls while the transfer
// is not terminal; when it ends, the server is reloaded (its node changed).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Undo2Icon, XIcon } from "lucide-react";
import { type ReactNode, type RefObject, useEffect, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { serverKeys } from "@/features/servers/server-queries";
import { StartTransferDialog } from "@/features/transfers/transfer-dialog";
import { TransferLog } from "@/features/transfers/transfer-log-view";
import {
  cancelAvailability,
  canRevert,
  isTerminal,
  type Transfer,
} from "@/features/transfers/transfer-model";
import { serverTransferQueryOptions, transferKeys } from "@/features/transfers/transfer-queries";
import { TransferFacts, TransferProgress } from "@/features/transfers/transfer-ui";
import { type AdminServer, api, isApiError, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function TransferSection({
  admin,
  deleting,
  onChanged,
}: {
  admin: AdminServer;
  deleting: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const server = admin.server;
  const query = useQuery(serverTransferQueryOptions(server.id));
  const [status, setStatus] = useState("");
  const transfer = query.data ?? null;
  const active = transfer !== null && !isTerminal(transfer.state);
  // The log stays after the end of a transfer that this page has seen running.
  const [watched, setWatched] = useState<string | undefined>(undefined);
  if (active && watched !== transfer.id) setWatched(transfer.id);
  // admin.servers.transfer is node-scoped (SPEC-0010 D4): a start needs it on
  // the server's node (the dialog offers only permitted targets), cancel and
  // revert on the source and the target node of the transfer (D2, D9, D24).
  const canStart = canPerform(user, "admin.servers.transfer", server);
  const canAct =
    transfer !== null &&
    canPerform(user, "admin.servers.transfer", { nodeId: transfer.source_node_id }) &&
    canPerform(user, "admin.servers.transfer", { nodeId: transfer.target_node_id });

  // A transfer that ended moved (or kept) the server: reload it once per end.
  const seenState = useRef<string | undefined>(undefined);
  useEffect(() => {
    const state = transfer?.state;
    const before = seenState.current;
    seenState.current = state;
    if (before === undefined || state === undefined || before === state) return;
    if (isTerminal(state)) {
      void onChanged();
      void queryClient.invalidateQueries({ queryKey: serverKeys.all });
    }
  }, [transfer?.state, onChanged, queryClient]);

  async function refresh(next?: Transfer) {
    if (next !== undefined) queryClient.setQueryData(transferKeys.server(server.id), next);
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: transferKeys.all }),
      queryClient.invalidateQueries({ queryKey: serverKeys.all }),
      onChanged(),
    ]);
  }

  const forbidden = isApiError(query.error, "forbidden");
  let body: ReactNode;
  if (query.isPending) {
    body = (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the transfer…`}
        </p>
        <Skeleton className="h-16 w-full" />
      </div>
    );
  } else if (forbidden) {
    // Not a failure to retry: this admin may open the server, not its transfers.
    body = (
      <p className="text-sm break-words text-muted-foreground" data-reason="transfer-forbidden">
        <Trans>You do not have permission to see the transfers of this server.</Trans>
      </p>
    );
  } else if (query.data === undefined) {
    body = (
      <LoadError
        compact
        title={t`The transfer could not be loaded.`}
        error={query.error}
        fallback={t`The transfer could not be loaded.`}
        onRetry={() => query.refetch()}
      />
    );
  } else if (transfer === null) {
    body = (
      <p className="text-sm text-muted-foreground" data-empty="transfer">
        <Trans>This server was never moved to another node.</Trans>
      </p>
    );
  } else {
    body = (
      <div className="flex min-w-0 flex-col gap-4" data-transfer={transfer.id}>
        {!active && (
          <p className="text-sm font-medium">
            <Trans>Last transfer</Trans>
          </p>
        )}
        {active && <TransferProgress transfer={transfer} />}
        <TransferFacts transfer={transfer} />
        {watched === transfer.id && <TransferLog key={transfer.id} transfer={transfer} />}
        {active && !canAct && canPerform(user, "admin.servers.transfer") && (
          <p className="text-sm break-words text-muted-foreground" data-reason="transfer-scope">
            <Trans>
              Canceling or reverting this transfer needs the transfer permission on both its source
              and its target node.
            </Trans>
          </p>
        )}
        {active && canAct && (
          <TransferActions
            transfer={transfer}
            serverId={server.id}
            serverName={server.name}
            headingRef={headingRef}
            onDone={async (next, message) => {
              setStatus(message);
              await refresh(next);
            }}
          />
        )}
      </div>
    );
  }

  // One failed poll takes nothing away: the log would lose the lines before it.
  const outdated = query.isError && query.data !== undefined && !forbidden;
  return (
    <PreviewSection title={t`Transfer`} headingRef={headingRef}>
      {outdated && (
        <p
          role="status"
          className="text-sm break-words text-muted-foreground"
          data-transfer-outdated=""
        >
          {active ? (
            <Trans>
              The transfer could not be refreshed. This is the last known state; the page keeps
              trying.
            </Trans>
          ) : (
            <Trans>The transfer could not be refreshed. This is the last known state.</Trans>
          )}
        </p>
      )}
      {body}
      {!deleting && canStart && query.data !== undefined && !forbidden && !active && (
        <StartTransferDialog
          admin={admin}
          disabled={false}
          finalFocus={headingRef}
          onStarted={async (next) => {
            setStatus(t`The transfer was started.`);
            await refresh(next);
          }}
        />
      )}
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
    </PreviewSection>
  );
}

function TransferActions({
  transfer,
  serverId,
  serverName,
  headingRef,
  onDone,
}: {
  transfer: Transfer;
  serverId: string;
  serverName: string;
  /** Focus target after a confirmed action: the trigger is disabled or gone then (review F4). */
  headingRef: RefObject<HTMLHeadingElement | null>;
  onDone: (next: Transfer, message: string) => Promise<void>;
}) {
  const { t } = useLingui();
  const reasonId = useId();
  const [confirm, setConfirmState] = useState<"cancel" | "revert" | undefined>(undefined);
  const confirmed = useRef(false);
  const setConfirm = (next: "cancel" | "revert" | undefined) => {
    if (next !== undefined) confirmed.current = false;
    setConfirmState(next);
  };
  const finalFocus = () => (confirmed.current ? (headingRef.current ?? true) : true);
  const cancel = cancelAvailability(transfer.state);
  const revert = canRevert(transfer.state);

  // Failures stay in the dialog (SudoConfirmDialog); a cancel that lost the race
  // against the commit answers transfer_committing, whose catalog text says so.
  async function send(kind: "cancel" | "revert") {
    const next = await unwrap(
      kind === "cancel"
        ? api.POST("/api/application/servers/{server_id}/transfer/cancel", {
            params: { path: { server_id: serverId } },
          })
        : api.POST("/api/application/servers/{server_id}/transfer/revert", {
            params: { path: { server_id: serverId } },
          }),
    );
    confirmed.current = true;
    await onDone(
      next,
      kind === "cancel" ? t`The transfer is being canceled.` : t`The transfer is being reverted.`,
    );
  }

  return (
    <div className="flex min-w-0 flex-col items-start gap-2">
      <div className="flex flex-wrap gap-2">
        {cancel !== "ended" && (
          <Button
            variant="outline"
            className="keeps-label"
            disabled={cancel !== "available"}
            aria-describedby={cancel !== "available" ? reasonId : undefined}
            onClick={() => setConfirm("cancel")}
          >
            <XIcon aria-hidden="true" />
            {cancel === "canceling" ? <Trans>Canceling…</Trans> : <Trans>Cancel transfer</Trans>}
          </Button>
        )}
        {revert && (
          <Button variant="outline" className="keeps-label" onClick={() => setConfirm("revert")}>
            <Undo2Icon aria-hidden="true" />
            <Trans>Revert to the source node</Trans>
          </Button>
        )}
      </div>
      {cancel === "committing" && (
        <p
          id={reasonId}
          className="text-sm break-words text-muted-foreground"
          data-reason="committing"
        >
          {revert ? (
            <Trans>
              The commit on the target node failed. A transfer can no longer be canceled once its
              commit started; revert it to run the server on the source node again.
            </Trans>
          ) : (
            <Trans>
              The commit on the target node has started, so the transfer can no longer be canceled.
              It finishes on its own; if the commit fails, you can revert it.
            </Trans>
          )}
        </p>
      )}
      {cancel === "reverting" && (
        <p
          id={reasonId}
          className="text-sm break-words text-muted-foreground"
          data-reason="reverting"
        >
          <Trans>
            The transfer is being reverted to the source node; it can no longer be canceled.
          </Trans>
        </p>
      )}
      {cancel === "canceling" && (
        <p id={reasonId} className="text-sm break-words text-muted-foreground">
          <Trans>The nodes are cleaning up. The server stays stopped on the source node.</Trans>
        </p>
      )}
      <SudoConfirmDialog
        open={confirm === "cancel"}
        onOpenChange={(open) => setConfirm(open ? "cancel" : undefined)}
        title={t`Cancel the transfer of ${serverName}?`}
        description={
          <Trans>
            The target node discards the copied data and the server stays stopped on its current
            node. Start it yourself afterwards.
          </Trans>
        }
        confirmLabel={t`Cancel transfer`}
        pendingLabel={t`Canceling…`}
        dismissLabel={t`Keep running`}
        finalFocus={finalFocus}
        onConfirm={() => send("cancel")}
      />
      <SudoConfirmDialog
        open={confirm === "revert"}
        onOpenChange={(open) => setConfirm(open ? "revert" : undefined)}
        title={t`Revert ${serverName} to the source node?`}
        description={
          <Trans>
            The target node removes what it received (once it is reachable again) and the server
            belongs to the source node again with its old allocations. Its data there was never
            deleted.
          </Trans>
        }
        confirmLabel={t`Revert`}
        pendingLabel={t`Reverting…`}
        destructive={false}
        finalFocus={finalFocus}
        onConfirm={() => send("revert")}
      />
    </div>
  );
}
