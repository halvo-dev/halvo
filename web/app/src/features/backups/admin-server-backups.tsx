// The backups part of `/admin/servers/$serverId` (SPEC-0006 D18, AC-29): the
// server's backup limit (0 = backups turned off) with its editor
// (`admin.servers.resources`) and a link to the server's backups in the
// global list. The panel checks the range again (422).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArchiveIcon } from "lucide-react";
import { buttonVariants } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { FeatureLimitForm } from "@/features/admin-servers/feature-limit-form";
import { backupKeys } from "@/features/backups/backup-model";
import { Fact, Facts } from "@/features/eggs/egg-preview";
import { serverKeys } from "@/features/servers/server-queries";
import { type AdminServer, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** D18: 0–1 000. */
export const BACKUP_LIMIT_MAX = 1000;

export function AdminServerBackups({
  admin,
  deleting,
  onChanged,
}: {
  admin: AdminServer;
  deleting: boolean;
  onChanged: () => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const server = admin.server;
  const canEdit = !deleting && canPerform(user, "admin.servers.resources", server);
  const current = server.backup_limit;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  async function save(limit: number): Promise<{ status: string } | { error: string }> {
    let saved: number;
    try {
      const limits = await unwrap(
        api.PATCH("/api/application/servers/{server_id}/feature-limits", {
          params: { path: { server_id: server.id } },
          body: { backup_limit: limit },
        }),
      );
      saved = limits.backup_limit;
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
      await queryClient.invalidateQueries({ queryKey: backupKeys.server(server.id) });
      await onChanged();
    } catch (failure) {
      return {
        error: failureText(i18n, failure, t`The backup limit could not be saved. Try again.`),
      };
    }
    return {
      status:
        saved === 0
          ? t`Backups are now turned off for this server.`
          : t`The backup limit is now ${n(saved)}.`,
    };
  }

  const link = canPerform(user, "admin.backups.read", { nodeId: server.node_id }) && (
    <Link
      to="/admin/backups"
      search={{ server_id: server.id }}
      className={cn(buttonVariants({ variant: "outline" }), "w-fit")}
    >
      <ArchiveIcon aria-hidden="true" />
      <Trans>Backups of this server</Trans>
    </Link>
  );

  return (
    <section aria-label={t`Backups`}>
      {canEdit ? (
        <FeatureLimitForm
          name="backup_limit"
          label={t`Backup limit`}
          hint={
            <Trans>
              0 to 1,000 backups the owner and subusers may keep. 0 turns backups off; existing
              backups stay.
            </Trans>
          }
          current={current ?? 0}
          max={BACKUP_LIMIT_MAX}
          saveLabel={t`Save the limit`}
          invalidText={t`Enter a whole number from 0 to 1,000.`}
          onSave={save}
        >
          {link}
        </FeatureLimitForm>
      ) : (
        <Card>
          <CardContent className="flex flex-col gap-4">
            <Facts>
              <Fact label={t`Backup limit`}>
                {current === undefined
                  ? "–"
                  : current === 0
                    ? t`0 (backups turned off)`
                    : n(current)}
              </Fact>
            </Facts>
            {link}
          </CardContent>
        </Card>
      )}
    </section>
  );
}
