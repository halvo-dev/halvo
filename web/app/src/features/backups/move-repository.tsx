// Move a gateway backup repository off a lost node (SPEC-0006 D115,
// TASK-0222, audit J-09). A gateway repository is stored on the backup
// gateway, not on its node; the panel only binds it to the node that may use
// it. When that node is gone (decommissioned, or unseen for a day), a root
// admin in sudo mode rebinds an orphaned gateway repository to another node:
// it gets a new gateway password there and the old node's password stops
// working. Then its backups can be restored or used to create a server on
// that node. The panel decides every request (auth_trust route class, S-01).
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRightLeftIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { backupKeys } from "@/features/backups/backup-model";
import { selectClass } from "@/features/eggs/form-fields";
import { useAllNodes } from "@/features/nodes/node-queries";
import { ApiError, api, type Node, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { useCurrentUser } from "@/lib/session";

/** A node unseen this long counts as lost (D115; the panel decides again). */
export const LOST_NODE_AFTER_MS = 24 * 60 * 60 * 1000;

/** Whether the panel would treat `node` as lost (decommissioned or unseen for a day). */
export function isNodeLost(node: Pick<Node, "decommissioned_at" | "last_seen_at">, now: number) {
  if (node.decommissioned_at !== null && node.decommissioned_at !== undefined) return true;
  if (node.last_seen_at === null) return true;
  return now - Date.parse(node.last_seen_at) >= LOST_NODE_AFTER_MS;
}

/** Moving is for root admins only (the auth_trust route class). */
export function useCanMoveRepositories() {
  return useCurrentUser()?.root_admin === true;
}

export function MoveRepositoryDialog({
  repositoryId,
  nodeId,
  label,
  onMoved,
}: {
  repositoryId: string;
  /** The node the repository is bound to now. */
  nodeId: string;
  /** What the trigger names for screen readers: the backup or server name. */
  label: string;
  /** Receives the success message when the caller shows it (the trigger may unmount). */
  onMoved?: (message: string) => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const sudo = useSudo();
  const queryClient = useQueryClient();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const [hidden, setHidden] = useState(false);
  const [destination, setDestination] = useState("");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const nodes = useAllNodes(open);
  const candidates = nodes.nodes.filter(
    (node) =>
      node.id !== nodeId &&
      (node.decommissioned_at === null || node.decommissioned_at === undefined),
  );
  const selected = destination !== "" ? destination : (candidates[0]?.id ?? "");

  async function openDialog() {
    try {
      if (!(await sudo.ensure())) return;
    } catch {
      // The dialog asks again after a sudo_required answer.
    }
    setDestination("");
    setError(undefined);
    setStatus("");
    setOpen(true);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    if (selected === "") {
      setError(t`Select the node to move the repository to.`);
      return;
    }
    setPending(true);
    setError(undefined);
    try {
      const done = await sudo.retryInDialog(
        async () => {
          await unwrap(
            api.POST("/api/application/backup-repositories/{repository_id}/move", {
              params: { path: { repository_id: repositoryId } },
              body: { node_id: selected },
            }),
          );
          return true;
        },
        { setHidden, close: () => setOpen(false) },
      );
      if (done === true) {
        const target = candidates.find((node) => node.id === selected)?.name ?? selected;
        setOpen(false);
        const message = t`The repository was moved to ${target}. Its backups can now be restored or used to create a server on that node.`;
        if (onMoved !== undefined) onMoved(message);
        else setStatus(message);
        await queryClient.invalidateQueries({ queryKey: backupKeys.all });
      }
    } catch (failure) {
      if (failure instanceof SudoCancelled) return;
      setError(
        failure instanceof ApiError && failure.code === "conflict"
          ? t`The repository cannot be moved: it must be a gateway repository of a deleted server, its node must be decommissioned or unseen for at least 24 hours, and the destination must be another node that is not decommissioned.`
          : failure instanceof ApiError && failure.code === "backup_repository_busy"
            ? t`The repository is busy with another operation. Try again later.`
            : failureText(i18n, failure, t`The repository could not be moved. Try again.`),
      );
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex flex-col items-start gap-1">
      <Button
        size="wrap"
        ref={triggerRef}
        variant="outline"
        aria-label={t`Move to another node: ${label}`}
        onClick={() => void openDialog()}
      >
        <ArrowRightLeftIcon aria-hidden="true" />
        <Trans>Move to another node…</Trans>
      </Button>
      <Dialog
        open={open && !hidden}
        onOpenChange={(next) => {
          if (!next && pending) return;
          setOpen(next);
          if (!next) setError(undefined);
        }}
      >
        <DialogContent size="md" finalFocus={hidden ? false : triggerRef}>
          <DialogTitle>{t`Move the backup repository`}</DialogTitle>
          <DialogDescription render={<div className="flex flex-col gap-2" />}>
            <span>
              <Trans>
                The backups of this repository are stored on the backup gateway, not on the lost
                node. Moving the repository gives the chosen node access to them: it gets a new
                gateway password, and the lost node's password stops working.
              </Trans>
            </span>
            <span>
              <Trans>
                Afterwards, restore a backup into a server on that node or choose “Create a server
                from it”. Nothing is copied, and the backups stay as they are.
              </Trans>
            </span>
          </DialogDescription>
          <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-4">
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-node`}>
                <Trans>Destination node</Trans>
              </Label>
              {nodes.loading ? (
                <p role="status" className="text-sm text-muted-foreground">
                  {t`Loading nodes…`}
                </p>
              ) : nodes.failed ? (
                <p role="alert" className="text-sm text-destructive">
                  {failureText(
                    i18n,
                    nodes.error,
                    t`The nodes could not be loaded. Check your connection and try again.`,
                  )}
                </p>
              ) : candidates.length === 0 ? (
                <p className="text-sm text-muted-foreground">
                  <Trans>There is no other node. Add a node first.</Trans>
                </p>
              ) : (
                <select
                  id={`${id}-node`}
                  className={selectClass}
                  value={selected}
                  onChange={(event) => setDestination(event.currentTarget.value)}
                >
                  {candidates.map((node) => (
                    <option key={node.id} value={node.id}>
                      {node.status === "online" ? node.name : t`${node.name} (not online)`}
                    </option>
                  ))}
                </select>
              )}
            </div>
            {error !== undefined && (
              <p role="alert" className="text-sm break-words text-destructive">
                {error}
              </p>
            )}
            <DialogFooter>
              <DialogClose render={<Button type="button" variant="outline" />}>
                <Trans>Cancel</Trans>
              </DialogClose>
              <Button
                type="submit"
                aria-busy={pending}
                aria-disabled={pending || candidates.length === 0}
              >
                {pending ? <Trans>Moving…</Trans> : <Trans>Move repository</Trans>}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </div>
  );
}

/**
 * The orphaned gateway repositories still bound to a decommissioned node
 * (D114, D115), each with the move action: the way back to its backups.
 */
export function LostNodeRepositories({ nodeId }: { nodeId: string }) {
  const { t } = useLingui();
  const headingId = useId();
  const [status, setStatus] = useState("");
  const query = useQuery({
    queryKey: [...backupKeys.admin(), "lost-node", nodeId],
    queryFn: () =>
      unwrap(
        api.GET("/api/application/backups", {
          params: { query: { node_id: nodeId, orphaned: true, limit: 100 } },
        }),
      ),
    retry: false,
  });
  const repositories = new Map<string, { server: string; backups: number }>();
  for (const backup of query.data?.data ?? []) {
    if (backup.target_kind === "node_local" || backup.deletion_state !== null) continue;
    const entry = repositories.get(backup.repository_id);
    if (entry === undefined) {
      repositories.set(backup.repository_id, { server: backup.origin_server_name, backups: 1 });
    } else {
      entry.backups += 1;
    }
  }
  return (
    <section
      aria-labelledby={headingId}
      className="flex flex-col gap-3"
      data-lost-node-repositories=""
    >
      <h3 id={headingId} className="font-medium">
        <Trans>Gateway backups of this node</Trans>
      </h3>
      <p className="text-sm text-muted-foreground">
        <Trans>
          These backups of the deleted servers are safe on the backup gateway. Move a repository to
          another node, then restore its backups there or create a server from one of them.
        </Trans>
      </p>
      {query.isPending ? (
        <div aria-busy="true" className="flex flex-col gap-2">
          <p role="status" className="sr-only">
            {t`Loading backups…`}
          </p>
          <Skeleton className="h-12 w-full" />
        </div>
      ) : query.isError ? (
        <LoadError
          compact
          title={t`The backups could not be loaded`}
          error={query.error}
          fallback={t`The backups could not be loaded`}
          onRetry={() => query.refetch()}
        />
      ) : repositories.size === 0 ? (
        <p className="text-sm">
          <Trans>No gateway backups are bound to this node any more.</Trans>
        </p>
      ) : (
        <ul className="flex flex-col gap-3" aria-labelledby={headingId}>
          {[...repositories].map(([repositoryId, entry]) => (
            <li
              key={repositoryId}
              className="flex flex-wrap items-center justify-between gap-3 rounded-md border p-3"
            >
              <span className="min-w-0 text-sm break-words">
                <Trans>
                  Deleted server “{entry.server}”:{" "}
                  <Plural value={entry.backups} one="# backup" other="# backups" />
                </Trans>
              </span>
              <MoveRepositoryDialog
                repositoryId={repositoryId}
                nodeId={nodeId}
                label={entry.server}
                onMoved={setStatus}
              />
            </li>
          ))}
        </ul>
      )}
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
    </section>
  );
}
