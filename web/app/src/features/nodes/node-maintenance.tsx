// Node maintenance mode (SPEC-0014 D70, D73, TASK-0183): while it is on, the
// client operations of the node's servers that reach the node (power, console,
// files, SFTP, backups, schedule runs) answer 409 node_maintenance for everyone,
// root admins included; server settings through the application API and the
// halvo CLI keep working. Turning it on asks for
// confirmation because it interrupts the users of every server on the node;
// turning it off takes effect with the next request.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { WrenchIcon } from "lucide-react";
import { useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { SettingsSection } from "@/components/layout/settings-layout";
import { Button } from "@/components/ui/button";
import { nodeKeys } from "@/features/nodes/node-queries";
import { plainRowClass } from "@/features/nodes/node-settings-ui";
import { api, type Node, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { cn } from "@/lib/utils";

export function NodeMaintenanceSection({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const on = node.maintenance_mode === true;
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const [done, setDone] = useState<"on" | "off" | undefined>(undefined);
  const toggleRef = useRef<HTMLButtonElement>(null);

  /** Resolves to the failure text, or undefined when the mode changed. */
  async function update(next: boolean): Promise<string | undefined> {
    if (pending) return undefined;
    setPending(true);
    setFailure(undefined);
    setDone(undefined);
    const body: Schemas["NodeSettingsUpdate"] = {
      disk_overallocation_percent: null,
      memory_overallocation_percent: null,
      reserved_shared_cores: null,
      memory_reserve_mib: null,
      maintenance_mode: next,
    };
    try {
      const updated = await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body,
        }),
      );
      queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
      void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
      setDone(next ? "on" : "off");
      return undefined;
    } catch (error) {
      const text = failureText(
        i18n,
        error,
        t`The maintenance mode could not be changed. Check your connection and try again.`,
      );
      setFailure(text);
      return text;
    } finally {
      setPending(false);
    }
  }

  return (
    <SettingsSection id="node-maintenance" title={t`Maintenance mode`}>
      <div
        className={cn(plainRowClass, "flex flex-col gap-4")}
        data-maintenance={on ? "on" : "off"}
      >
        <p className="text-sm text-muted-foreground">
          {on ? (
            <Trans>
              Maintenance mode is on. Nobody, admins included, can start or stop the servers on this
              node, use their console, files or SFTP, or create, restore, download or delete their
              backups in the panel, and scheduled tasks do not run. Server settings in the admin
              pages and the halvo command line keep working.
            </Trans>
          ) : (
            <Trans>
              Turn on maintenance mode before you work on the node. Nobody, admins included, can
              then use power actions, the console, files, SFTP, backups or schedules for its servers
              in the panel until you turn it off; server settings in the admin pages and the halvo
              command line keep working. Automatic deployment skips the node.
            </Trans>
          )}
        </p>
        <div className="flex flex-wrap items-center gap-3">
          <Button
            size="wrap"
            ref={toggleRef}
            className="keeps-label"
            variant={on ? "default" : "outline"}
            aria-busy={pending}
            aria-disabled={pending}
            onClick={() => {
              if (pending) return;
              if (on) void update(false);
              else setConfirmOpen(true);
            }}
          >
            <WrenchIcon aria-hidden="true" />
            {on ? (
              pending ? (
                <Trans>Turning off…</Trans>
              ) : (
                <Trans>Turn off maintenance mode</Trans>
              )
            ) : (
              <Trans>Turn on maintenance mode</Trans>
            )}
          </Button>
        </div>
        <p role="status" className="text-sm empty:sr-only" data-maintenance-status="">
          {done === "on" && <Trans>Maintenance mode is on.</Trans>}
          {done === "off" && <Trans>Maintenance mode is off. The servers can be used again.</Trans>}
        </p>
        {failure !== undefined && !confirmOpen && (
          <p role="alert" className="text-sm break-words text-destructive">
            {failure}
          </p>
        )}
      </div>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        finalFocus={toggleRef}
        size="md"
        title={t`Turn on maintenance mode for ${node.name}?`}
        description={
          <Trans>
            Nobody, admins included, can start or stop the servers on this node, use their console,
            files or SFTP, or create, restore, download or delete their backups in the panel. Open
            console, file and SFTP sessions end within ten minutes, commands that are already queued
            still run, and scheduled tasks fail until you turn maintenance mode off. Running servers
            keep running.
          </Trans>
        }
        confirmLabel={t`Turn on maintenance mode`}
        pendingLabel={t`Turning on…`}
        onConfirm={() => update(true)}
      />
    </SettingsSection>
  );
}
