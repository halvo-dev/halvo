// What needs a hand on the dashboard, right under the banner: the incident
// first (TASK-0434 AC-03), then one compact list with the failed health
// checks, the admins without a second factor and the open setup steps. Each
// row is a short cause and the next step the caller may take. Nothing to do,
// nothing shown.
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { ChevronRightIcon, InfoIcon, TriangleAlertIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useNumber } from "@/features/admin/admin-ui";
import { DashboardIncidents } from "@/features/admin-dashboard/dashboard-incidents";
import type { NodeOptions } from "@/features/nodes/node-queries";
import type { Schemas } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

type AdminDashboard = Schemas["AdminDashboard"];

interface Notice {
  key: string;
  title: string;
  body: ReactNode;
  /** The next step; absent when the caller may not take it. */
  action: ReactNode;
}

const stepClass =
  "inline-flex min-h-6 shrink-0 items-center gap-1 rounded-sm text-sm font-medium text-primary hover:underline hover:underline-offset-4 pointer-coarse:-my-2.5 pointer-coarse:min-h-11";

/** Whether the panel returned anything the notices show, apart from an incident. */
export function hasNotices(data: AdminDashboard): boolean {
  return (
    (data.admins_without_mfa ?? 0) > 0 ||
    (data.health?.failed_count ?? 0) > 0 ||
    data.onboarding_nodes === true ||
    data.onboarding_eggs === true ||
    data.onboarding_backup_target === true ||
    data.onboarding_mail === true
  );
}

export function DashboardNotices({ data, nodes }: { data: AdminDashboard; nodes: NodeOptions }) {
  return (
    <>
      {data.nodes !== undefined && <DashboardIncidents nodes={nodes} />}
      {hasNotices(data) && <NoticeList data={data} />}
    </>
  );
}

function NoticeList({ data }: { data: AdminDashboard }) {
  const { t } = useLingui();
  const n = useNumber();
  const user = useCurrentUser();
  const step = (allowed: boolean, link: ReactNode) => (allowed ? link : undefined);
  const chevron = <ChevronRightIcon aria-hidden="true" className="size-3.5" />;

  const failed = data.health?.failed_count ?? 0;
  const withoutMfa = data.admins_without_mfa ?? 0;
  const setup: Notice[] = [];
  if (data.onboarding_nodes === true) {
    setup.push({
      key: "nodes",
      title: t`No node yet`,
      body: (
        <Trans>Servers run on nodes. Add a node and run the shown command on that machine.</Trans>
      ),
      action: step(
        canPerform(user, "admin.nodes.read") && canPerform(user, "admin.nodes.manage"),
        <Link to="/admin/nodes" className={stepClass}>
          <Trans>Add a node</Trans>
          {chevron}
        </Link>,
      ),
    });
  }
  if (data.onboarding_eggs === true) {
    setup.push({
      key: "eggs",
      title: t`No egg yet`,
      body: (
        <Trans>
          An egg describes how a game server is installed and started. Import one first.
        </Trans>
      ),
      action: step(
        canPerform(user, "admin.eggs.manage"),
        <Link to="/admin/eggs/import" className={stepClass}>
          <Trans>Import an egg</Trans>
          {chevron}
        </Link>,
      ),
    });
  }
  if (data.onboarding_backup_target === true) {
    setup.push({
      key: "backup-target",
      title: t`No backup target`,
      body: <Trans>Without a backup target, no server can be backed up.</Trans>,
      action: step(
        canPerform(user, "admin.backup_targets.manage"),
        <Link to="/admin/backups/targets" className={stepClass}>
          <Trans>Set up a backup target</Trans>
          {chevron}
        </Link>,
      ),
    });
  }
  if (data.onboarding_mail === true) {
    setup.push({
      key: "mail",
      title: t`Mail is not set up`,
      body: (
        <Trans>
          Without an SMTP server, Halvo sends no password reset, setup or notification mails.
        </Trans>
      ),
      action: step(
        canPerform(user, "admin.settings.manage"),
        <Link to="/admin/settings/mail" className={stepClass}>
          <Trans>Set up mail</Trans>
          {chevron}
        </Link>,
      ),
    });
  }

  return (
    <div
      data-dashboard="notices"
      className="flex min-w-0 flex-col divide-y overflow-hidden rounded-xl border bg-card text-sm [--card-inset:16px] sm:[--card-inset:23px]"
    >
      {failed > 0 && (
        <NoticeRow
          tone="warning"
          notice={{
            key: "health-checks",
            title: failed === 1 ? t`1 check failed` : t`${n(failed)} checks failed`,
            body: <Trans>The last panel health check found a problem.</Trans>,
            action: (
              <Link to="/admin/health" className={stepClass}>
                <Trans>Health details</Trans>
                {chevron}
              </Link>
            ),
          }}
        />
      )}
      {withoutMfa > 0 && (
        <NoticeRow
          tone="warning"
          alert
          notice={{
            key: "admins-without-mfa",
            title:
              withoutMfa === 1
                ? t`1 admin has no second factor`
                : t`${n(withoutMfa)} admins have no second factor`,
            body: (
              <Trans>
                A stolen password is enough to take over these accounts. Ask them to add a second
                factor, or require one for admins in the security settings.
              </Trans>
            ),
            action: step(
              canPerform(user, "admin.settings.manage"),
              <Link to="/admin/settings" hash="sign-in" className={stepClass}>
                <Trans>Security settings</Trans>
                {chevron}
              </Link>,
            ),
          }}
        />
      )}
      {setup.length > 0 && (
        <section aria-labelledby="dashboard-setup" className="min-w-0">
          {/* One open step says enough by itself; several get their heading. */}
          <h2
            id="dashboard-setup"
            className={cn(
              setup.length === 1 ? "sr-only" : "px-(--card-inset) pt-3 pb-1 text-sm font-semibold",
            )}
          >
            <Trans>Finish the setup</Trans>
          </h2>
          <ul className="flex min-w-0 flex-col divide-y">
            {setup.map((notice) => (
              <li key={notice.key}>
                <NoticeRow tone="info" notice={notice} />
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}

function NoticeRow({
  notice,
  tone,
  alert,
}: {
  notice: Notice;
  tone: "warning" | "info";
  alert?: boolean;
}) {
  const Icon = tone === "warning" ? TriangleAlertIcon : InfoIcon;
  return (
    <div
      role={alert === true ? "alert" : undefined}
      data-hint={notice.key}
      // The icon, the first line and the step share one 24 px line; the 44 px
      // of the step on touch reach into the row's padding.
      className="flex min-w-0 flex-wrap items-start gap-x-3 gap-y-1 px-(--card-inset) py-2.5"
    >
      <Icon
        aria-hidden="true"
        className={cn("mt-1 size-4 shrink-0", tone === "warning" ? "text-warning" : "text-info")}
      />
      <p className="min-w-0 flex-1 leading-6 break-words text-muted-foreground">
        <strong className="mr-1.5 font-semibold text-foreground">{notice.title}</strong>{" "}
        {notice.body}
      </p>
      {notice.action !== undefined && (
        <div className="flex max-[580px]:w-full max-[580px]:pl-7">{notice.action}</div>
      )}
    </div>
  );
}
