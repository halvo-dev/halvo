// Decommission and delete a lost node (SPEC-0006 D114, SPEC-0011 D50,
// TASK-0218, audit F-02). Only a root admin in sudo mode may do either
// (the auth_trust route class). Decommissioning fences the node (a daemon
// that returns must re-enroll), deletes every server of the node in the
// panel, finishes its transfers and forgets its node-local backups; gateway
// backups stay, and "create from backup" on another node brings a server
// back. Afterwards the empty node can be deleted.
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { PowerOffIcon, Trash2Icon } from "lucide-react";
import { type ComponentProps, useId, useRef, useState } from "react";
import { SettingsPanel, SettingsSection } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SudoConfirmDialog } from "@/features/account/account-ui";
import { adminKeys } from "@/features/admin-servers/admin-queries";
import { useSudo } from "@/features/auth/sudo";
import { LostNodeRepositories } from "@/features/backups/move-repository";
import { checkboxClass } from "@/features/eggs/form-fields";
import { nodeKeys } from "@/features/nodes/node-queries";
import { plainRowClass } from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

type Result = Schemas["NodeDecommissionResult"];

/** The section on the node page; rendered for root admins only. */
export function NodeDecommissionSection({ node }: { node: Node }) {
  const user = useCurrentUser();
  if (user?.root_admin !== true) return null;
  return <DecommissionSection node={node} />;
}

function DecommissionSection({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const [result, setResult] = useState<Result | undefined>(undefined);
  const decommissioned = node.decommissioned_at !== null && node.decommissioned_at !== undefined;
  const online = node.status === "online";
  const deletable = decommissioned || node.status === "pending_enrollment";
  const when = decommissioned ? formatDateTime(node.decommissioned_at as string, i18n.locale) : "";
  return (
    <SettingsSection id="node-decommission" title={t`Decommission node`} framed={false}>
      <SettingsPanel className="border-danger-line">
        <div
          className={cn(plainRowClass, "flex flex-col gap-4")}
          data-decommissioned={decommissioned ? "yes" : "no"}
        >
          {decommissioned ? (
            <p className="text-sm">
              <Trans>
                This node was decommissioned on {when}. Its daemon can only connect again after a
                new enrollment. Delete the node once nothing is left on it.
              </Trans>
            </p>
          ) : (
            <p className="text-sm text-muted-foreground">
              <Trans>
                Use this only when the node's host is permanently gone. Decommissioning locks the
                node out and deletes all of its servers in the panel, so their owners can delete
                their accounts and the node can be removed.
              </Trans>
            </p>
          )}
          {online && !decommissioned && (
            <p className="text-sm" data-decommission-online="">
              <Trans>
                The node is online. Stop its daemon first: a node that still answers is not lost,
                and its servers can be moved or deleted normally.
              </Trans>
            </p>
          )}
          <div className="flex flex-wrap items-center gap-3">
            <DecommissionDialog
              node={node}
              disabled={online && !decommissioned}
              onDone={setResult}
            />
            {deletable && <DeleteNodeDialog node={node} />}
          </div>
          <p role="status" className="text-sm empty:sr-only" data-decommission-status="">
            {result !== undefined && <ResultText result={result} />}
          </p>
          {(decommissioned || result !== undefined) && <LostNodeRepositories nodeId={node.id} />}
        </div>
      </SettingsPanel>
    </SettingsSection>
  );
}

function ResultText({ result }: { result: Result }) {
  const purged = result.servers_purged;
  const waiting = result.servers_waiting;
  const kept = result.servers_kept;
  const lost = result.node_local_repositories_lost;
  return (
    <>
      <Trans>The node was decommissioned.</Trans>{" "}
      <Plural value={purged} one="# server was deleted." other="# servers were deleted." />
      {waiting > 0 && (
        <>
          {" "}
          <Plural
            value={waiting}
            one="# server is deleted once another node has confirmed a transfer cleanup."
            other="# servers are deleted once another node has confirmed a transfer cleanup."
          />
        </>
      )}
      {kept > 0 && (
        <>
          {" "}
          <Plural
            value={kept}
            one="# server moves back to the node it was transferred from."
            other="# servers move back to the node they were transferred from."
          />
        </>
      )}
      {lost > 0 && (
        <>
          {" "}
          <Plural
            value={lost}
            one="# backup repository on the node itself is lost."
            other="# backup repositories on the node itself are lost."
          />
        </>
      )}
    </>
  );
}

/** A destructive dialog that runs `action` in sudo mode (asked first, retried once). */
function SudoDialog({
  action,
  failureFor,
  ...props
}: Omit<ComponentProps<typeof SudoConfirmDialog>, "onConfirm" | "failureText" | "size"> & {
  failureFor: (error: unknown) => string;
  action: () => Promise<void>;
}) {
  return <SudoConfirmDialog {...props} size="md" onConfirm={action} failureText={failureFor} />;
}

function DecommissionDialog({
  node,
  disabled,
  onDone,
}: {
  node: Node;
  disabled: boolean;
  onDone: (result: Result) => void;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const nameId = useId();
  const keepId = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState("");
  const [keepBackups, setKeepBackups] = useState(true);
  const name = node.name;
  const decommissioned = node.decommissioned_at !== null && node.decommissioned_at !== undefined;

  async function openDialog() {
    try {
      if (!(await sudo.ensure())) return;
    } catch {
      // The dialog asks again after a sudo_required answer.
    }
    setTyped("");
    setKeepBackups(true);
    setOpen(true);
  }

  async function decommission() {
    const result = await unwrap(
      api.POST("/api/application/nodes/{node_id}/decommission", {
        params: { path: { node_id: node.id } },
        body: { confirm_name: typed, keep_backups: keepBackups },
      }),
    );
    onDone(result);
    await queryClient.invalidateQueries({ queryKey: nodeKeys.all });
    await queryClient.invalidateQueries({ queryKey: adminKeys.allServers });
  }

  return (
    <>
      <Button
        size="wrap"
        ref={triggerRef}
        variant={decommissioned ? "outline" : "destructive"}
        disabled={disabled}
        onClick={() => void openDialog()}
      >
        <PowerOffIcon aria-hidden="true" />
        {decommissioned ? <Trans>Decommission again…</Trans> : <Trans>Decommission node…</Trans>}
      </Button>
      <SudoDialog
        open={open}
        onOpenChange={setOpen}
        finalFocus={triggerRef}
        title={t`Decommission ${name}?`}
        description={
          <>
            <span>
              <Trans>This cannot be undone. Decommissioning:</Trans>
            </span>
            <ul className="list-disc ps-5">
              <li>
                <Trans>
                  locks the node out: its daemon is refused and can only return with a new
                  enrollment,
                </Trans>
              </li>
              <li>
                <Trans>
                  deletes every server of the node in the panel for good; owners and subusers lose
                  access at once, and their databases are kept as orphans for cleanup,
                </Trans>
              </li>
              <li>
                <Trans>
                  ends the node's transfers: unfinished ones fail, and a server that was being moved
                  onto this node goes back to its previous node,
                </Trans>
              </li>
              <li>
                <Trans>loses every backup that is stored on the node itself.</Trans>
              </li>
            </ul>
            <span>
              <Trans>
                Backups on a backup gateway are not lost: to bring a server back, move their
                repository to another node (offered here after the decommission), then choose
                “Create a server from it” on one of its backups.
              </Trans>
            </span>
          </>
        }
        confirmLabel={t`Decommission node`}
        pendingLabel={t`Decommissioning…`}
        confirmDisabled={typed !== name}
        failureFor={(error) =>
          error instanceof ApiError && error.code === "conflict"
            ? t`The node is online again or one of its transfers changed meanwhile. Stop its daemon and try again.`
            : failureText(i18n, error, t`The node could not be decommissioned. Try again.`)
        }
        action={decommission}
      >
        <div className="flex flex-col gap-1">
          <Label htmlFor={keepId} className="w-fit cursor-pointer leading-snug">
            <input
              id={keepId}
              type="checkbox"
              className={checkboxClass}
              checked={keepBackups}
              onChange={(event) => setKeepBackups(event.currentTarget.checked)}
              aria-describedby={`${keepId}-hint`}
            />
            {t`Keep the gateway backups`}
          </Label>
          <p id={`${keepId}-hint`} className="text-sm text-muted-foreground">
            {keepBackups ? (
              <Trans>
                The gateway backups stay in the backup list as backups of deleted servers.
              </Trans>
            ) : (
              <Trans>
                The gateway backups of these servers are deleted too, so nothing can be recovered.
              </Trans>
            )}
          </p>
        </div>
        <div className="flex flex-col gap-1">
          <Label htmlFor={nameId}>
            <Trans>Type the node name “{name}” to confirm</Trans>
          </Label>
          <Input
            id={nameId}
            value={typed}
            autoComplete="off"
            spellCheck={false}
            onChange={(event) => setTyped(event.currentTarget.value)}
          />
        </div>
      </SudoDialog>
    </>
  );
}

function DeleteNodeDialog({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const name = node.name;

  async function remove() {
    await unwrap(
      api.DELETE("/api/application/nodes/{node_id}", { params: { path: { node_id: node.id } } }),
    );
    queryClient.removeQueries({ queryKey: nodeKeys.detail(node.id) });
    await queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
    await navigate({ to: "/admin/nodes" });
  }

  return (
    <>
      <Button size="wrap" ref={triggerRef} variant="destructive" onClick={() => setOpen(true)}>
        <Trash2Icon aria-hidden="true" />
        <Trans>Delete node…</Trans>
      </Button>
      <SudoDialog
        open={open}
        onOpenChange={setOpen}
        finalFocus={triggerRef}
        title={t`Delete ${name}?`}
        description={
          <span>
            <Trans>
              The node, its ports and its bindings to mounts are removed. A mount that is limited to
              this node only is deleted with it. This cannot be undone.
            </Trans>
          </span>
        }
        confirmLabel={t`Delete node`}
        pendingLabel={t`Deleting…`}
        confirmDisabled={false}
        failureFor={(error) =>
          error instanceof ApiError && error.code === "conflict"
            ? t`The node cannot be deleted yet: servers, unfinished transfers or backup repositories are still on it, a database host is limited to it, or it is online. Decommission it, delete or reuse its backups, or change the database host's nodes first.`
            : failureText(i18n, error, t`The node could not be deleted. Try again.`)
        }
        action={remove}
      />
    </>
  );
}
