// The caller's own backup mails for one server (SPEC-0008 D14, P-CROSS-04):
// `backup_finished` separately for manual and scheduled backups, default off.
// Per user and server; the instance toggle `mail.notify.backup_finished`
// (admin mail settings) can turn the mail off for everyone.
// TASK-0306 (density rule 5): a "Notifications" button beside the backups'
// heading opens the settings in a side sheet instead of a card below the list.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { BellIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { LoadError } from "@/components/load-error";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
  useSheetDirty,
} from "@/components/ui/side-sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { type NotificationSettings, settingsKeys } from "@/features/admin-settings/settings-model";
import { checkboxClass } from "@/features/eggs/form-fields";
import { api, type Server, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { useUnsavedChangesGuard } from "@/lib/unsaved";

export function BackupNotifications({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "server.details.read", server);
  if (!allowed) return null;
  return (
    <SideSheet>
      {/* The app header's bell is "Notifications" already; this name says whose. */}
      <SideSheetTrigger aria-label={t`Backup notifications`} render={<Button variant="outline" />}>
        <BellIcon aria-hidden="true" />
        <Trans>Notifications</Trans>
      </SideSheetTrigger>
      <SideSheetContent size="sm">
        <NotificationSheet server={server} />
      </SideSheetContent>
    </SideSheet>
  );
}

function NotificationSheet({ server }: { server: Server }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const query = useQuery({
    queryKey: settingsKeys.notifications(server.id),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/notification-settings", {
          params: { path: { server_id: server.id } },
        }),
      ),
    retry: false,
  });
  const email = user?.email ?? "";
  const header = (
    <SideSheetHeader>
      <SideSheetTitle>{t`Backup mails`}</SideSheetTitle>
      <SideSheetDescription>
        <Trans>
          Get a mail to {email} when a backup of this server has finished or failed. This only
          applies to you.
        </Trans>
      </SideSheetDescription>
    </SideSheetHeader>
  );
  if (query.isSuccess) {
    return <NotificationForm server={server} current={query.data} header={header} />;
  }
  return (
    <>
      {header}
      <SideSheetBody>
        {query.isPending ? (
          <div aria-busy="true">
            <p role="status" className="sr-only">
              {t`Loading your mail settings…`}
            </p>
            <Skeleton className="h-16 w-full" />
          </div>
        ) : (
          <LoadError
            title={<Trans>Your mail settings could not be loaded</Trans>}
            error={query.error}
            onRetry={() => query.refetch()}
          />
        )}
      </SideSheetBody>
      <SideSheetFooter>
        <SideSheetClose render={<Button type="button" variant="outline" />}>
          <Trans>Close</Trans>
        </SideSheetClose>
      </SideSheetFooter>
    </>
  );
}

function NotificationForm({
  server,
  current,
  header,
}: {
  server: Server;
  current: NotificationSettings;
  header: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const queryClient = useQueryClient();
  const id = useId();
  const [manual, setManual] = useState(current.backup_finished_manual);
  const [scheduled, setScheduled] = useState(current.backup_finished_scheduled);
  const [status, setStatus] = useState("");
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const dirty =
    manual !== current.backup_finished_manual || scheduled !== current.backup_finished_scheduled;
  useUnsavedChangesGuard(dirty && !pending);
  useSheetDirty(dirty && !pending);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    if (!dirty) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setStatus("");
    setPending(true);
    try {
      const saved = await unwrap(
        api.PATCH("/api/client/servers/{server_id}/notification-settings", {
          params: { path: { server_id: server.id } },
          body: { backup_finished_manual: manual, backup_finished_scheduled: scheduled },
        }),
      );
      queryClient.setQueryData(settingsKeys.notifications(server.id), saved);
      setManual(saved.backup_finished_manual);
      setScheduled(saved.backup_finished_scheduled);
      setStatus(t`Your mail settings were saved.`);
    } catch (error) {
      setFormError(failureText(i18n, error, t`Your mail settings could not be saved. Try again.`));
    } finally {
      setPending(false);
    }
  }

  return (
    <form
      className="flex min-h-0 flex-1 flex-col"
      onSubmit={(event) => void submit(event)}
      noValidate
      aria-label={t`Backup mails`}
    >
      {header}
      <SideSheetBody>
        <fieldset className="flex flex-col gap-3">
          <legend className="mb-2 text-sm font-medium">{t`Send me a mail for`}</legend>
          <Label htmlFor={`${id}-manual`} className="w-fit cursor-pointer leading-snug">
            <input
              id={`${id}-manual`}
              type="checkbox"
              className={checkboxClass}
              checked={manual}
              onChange={(event) => setManual(event.currentTarget.checked)}
            />
            <Trans>Manual backups</Trans>
          </Label>
          <Label htmlFor={`${id}-scheduled`} className="w-fit cursor-pointer leading-snug">
            <input
              id={`${id}-scheduled`}
              type="checkbox"
              className={checkboxClass}
              checked={scheduled}
              onChange={(event) => setScheduled(event.currentTarget.checked)}
            />
            <Trans>Scheduled backups</Trans>
          </Label>
        </fieldset>
        {formError !== undefined && (
          <p role="alert" className="text-sm break-words text-destructive">
            {formError}
          </p>
        )}
        <p role="status" className="text-sm break-words">
          {status}
        </p>
      </SideSheetBody>
      <SideSheetFooter>
        <SideSheetClose render={<Button type="button" variant="outline" />}>
          <Trans>Close</Trans>
        </SideSheetClose>
        <Button type="submit" aria-busy={pending} aria-disabled={pending}>
          {pending ? <Trans>Saving…</Trans> : <Trans>Save</Trans>}
        </Button>
      </SideSheetFooter>
    </form>
  );
}
