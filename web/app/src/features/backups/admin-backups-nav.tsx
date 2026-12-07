// The sections of the admin backup area (SPEC-0006 AC-29). Links are hidden by
// the caller's permissions only; the panel answers 403 otherwise (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { SectionTabs, sectionTabClass } from "@/components/layout/section-tabs";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { backupKeys } from "@/features/backups/backup-model";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** The shared `/admin/backups/targets` list query (admin.backup_targets.manage). */
export function backupTargetsQueryOptions(enabled: boolean) {
  return {
    queryKey: backupKeys.targets(),
    queryFn: () => unwrap(api.GET("/api/application/backup-targets")),
    enabled,
    retry: false,
  } as const;
}

export function useBackupTargets(enabled = true) {
  const user = useCurrentUser();
  return useQuery(
    backupTargetsQueryOptions(enabled && canPerform(user, "admin.backup_targets.manage")),
  );
}

export function AdminBackupsNav() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canRead = canPerform(user, "admin.backups.read");
  const canTargets = canPerform(user, "admin.backup_targets.manage");
  return (
    <SectionTabs label={t`Backup sections`}>
      {canRead && (
        <li>
          <Link
            to="/admin/backups"
            activeOptions={{ exact: true, includeSearch: false }}
            className={sectionTabClass}
          >
            <Trans>All backups</Trans>
          </Link>
        </li>
      )}
      {canTargets && (
        <li>
          <Link to="/admin/backups/targets" className={sectionTabClass}>
            <Trans>Targets</Trans>
          </Link>
        </li>
      )}
      {canRead && (
        <li>
          <Link
            to="/admin/backups/suspicious"
            activeOptions={{ includeSearch: false }}
            className={sectionTabClass}
          >
            <Trans>Suspicious data</Trans>
          </Link>
        </li>
      )}
      {canRead && (
        <li>
          <Link to="/admin/backups/recovery" className={sectionTabClass}>
            <Trans>Recovery</Trans>
          </Link>
        </li>
      )}
    </SectionTabs>
  );
}

/** Header, section tabs and the "no permission" state of one admin backup page. */
export function AdminBackupsFrame({
  title,
  description,
  info,
  action,
  allowed,
  noPermission,
  children,
}: {
  title: string;
  /** One short sentence (≤ ~70 characters); longer help goes into `info`. */
  description: ReactNode;
  info?: ReactNode;
  action?: ReactNode;
  allowed: boolean;
  noPermission: string;
  children: ReactNode;
}) {
  return (
    <>
      <PageHeader
        title={title}
        description={description}
        info={info}
        action={action}
        tabs={<AdminBackupsNav />}
      />
      {allowed ? (
        children
      ) : (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>{noPermission}</AlertDescription>
        </Alert>
      )}
    </>
  );
}
