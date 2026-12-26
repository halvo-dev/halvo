// The backups part of `/admin/servers/$serverId` (SPEC-0006 D18, AC-29): the
// server's backup limit (0 = backups turned off) with its editor
// (`admin.servers.resources`) and a link to the server's backups in the
// global list. The panel checks the range again (422).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArchiveIcon } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { Button, buttonVariants } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { backupKeys } from "@/features/backups/backup-model";
import { Fact, Facts, PreviewSection } from "@/features/eggs/egg-preview";
import { serverKeys } from "@/features/servers/server-queries";
import { type AdminServer, api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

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
  const id = useId();
  const queryClient = useQueryClient();
  const server = admin.server;
  const [error, setError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const canEdit = !deleting && canPerform(user, "admin.servers.resources", server);
  const current = server.backup_limit;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    const raw = String(new FormData(event.currentTarget).get("backup_limit") ?? "").trim();
    const value = Number(raw);
    if (raw === "" || !Number.isInteger(value) || value < 0 || value > BACKUP_LIMIT_MAX) {
      setError(t`Enter a whole number from 0 to 1,000.`);
      event.currentTarget.querySelector<HTMLElement>('[name="backup_limit"]')?.focus();
      return;
    }
    setError(undefined);
    setStatus("");
    setPending(true);
    try {
      const saved = await unwrap(
        api.PATCH("/api/application/servers/{server_id}/feature-limits", {
          params: { path: { server_id: server.id } },
          body: { backup_limit: value },
        }),
      );
      setStatus(
        saved.backup_limit === 0
          ? t`Backups are now turned off for this server.`
          : t`The backup limit is now ${n(saved.backup_limit)}.`,
      );
      await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
      await queryClient.invalidateQueries({ queryKey: backupKeys.server(server.id) });
      await onChanged();
    } catch (failure) {
      setError(failureText(i18n, failure, t`The backup limit could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <PreviewSection title={t`Backups`}>
      <Facts>
        <Fact label={t`Backup limit`}>
          {current === undefined ? "–" : current === 0 ? t`0 (backups turned off)` : n(current)}
        </Fact>
      </Facts>
      {canEdit && (
        <form noValidate onSubmit={(event) => void submit(event)} className="flex flex-col gap-2">
          <Label htmlFor={`${id}-limit`}>{t`Backup limit`}</Label>
          <div className="flex flex-wrap items-start gap-2">
            <Input
              id={`${id}-limit`}
              name="backup_limit"
              type="number"
              inputMode="numeric"
              min={0}
              max={BACKUP_LIMIT_MAX}
              step={1}
              defaultValue={current ?? 0}
              autoComplete="off"
              className="h-10 w-32 tabular-nums"
              aria-invalid={error !== undefined}
              aria-describedby={`${id}-limit-hint${error !== undefined ? ` ${id}-limit-error` : ""}`}
            />
            <Button type="submit" variant="outline" aria-busy={pending} aria-disabled={pending}>
              {pending ? <Trans>Saving…</Trans> : <Trans>Save the limit</Trans>}
            </Button>
          </div>
          <p id={`${id}-limit-hint`} className="text-sm text-muted-foreground">
            <Trans>
              0 to 1,000 backups the owner and subusers may keep. 0 turns backups off; existing
              backups stay.
            </Trans>
          </p>
          {error !== undefined && (
            <p id={`${id}-limit-error`} className="text-sm text-destructive">
              {error}
            </p>
          )}
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </form>
      )}
      {canPerform(user, "admin.backups.read", { nodeId: server.node_id }) && (
        <div>
          <Link
            to="/admin/backups"
            search={{ server_id: server.id }}
            className={buttonVariants({ variant: "outline" })}
          >
            <ArchiveIcon aria-hidden="true" />
            <Trans>Backups of this server</Trans>
          </Link>
        </div>
      )}
    </PreviewSection>
  );
}
