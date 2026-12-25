import { useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { PlusIcon } from "lucide-react";
import type { ReactNode } from "react";
import { PanoramaBanner } from "@/components/illustrations/panorama";
import { buttonVariants } from "@/components/ui/button";
import { useNumber } from "@/features/admin/admin-ui";
import type { Schemas } from "@/lib/api";
import { BRAND_NAME } from "@/lib/brand";
import { headingFocusClass } from "@/lib/focus";
import { cn } from "@/lib/utils";

type Dashboard = Schemas["AdminDashboard"];

/** Counts are a snapshot. Missing widgets never turn into zeroes or an all-clear. */
export function dashboardAllClear(data: Dashboard | undefined) {
  return (
    data?.servers !== undefined &&
    data.servers.total > 0 &&
    data.servers.running === data.servers.total &&
    data.nodes !== undefined &&
    data.nodes.total > 0 &&
    data.nodes.online === data.nodes.total &&
    data.health?.status === "ok" &&
    data.health.failed_count === 0 &&
    !data.health.stale &&
    data.admins_without_mfa === 0 &&
    data.onboarding_nodes === false &&
    data.onboarding_eggs === false &&
    data.onboarding_backup_target === false &&
    data.onboarding_mail === false
  );
}

export function DashboardBanner({
  data,
  loading,
  canCreate,
  showAllClear,
  children,
}: {
  data: Dashboard | undefined;
  loading: boolean;
  canCreate: boolean;
  showAllClear: boolean;
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const n = useNumber();
  const servers = data?.servers;
  const nodes = data?.nodes;
  const serverLabel =
    servers === undefined
      ? undefined
      : servers.total === 0
        ? t`No servers yet`
        : servers.total === 1
          ? t`${n(servers.running)} of 1 server running`
          : t`${n(servers.running)} of ${n(servers.total)} servers running`;
  const nodeLabel =
    nodes === undefined
      ? undefined
      : nodes.total === 0
        ? t`No node yet`
        : nodes.total === 1
          ? t`${n(nodes.online)} of 1 node online`
          : t`${n(nodes.online)} of ${n(nodes.total)} nodes online`;
  return (
    <div className="min-w-0">
      <title>{`${t`Dashboard`} · ${BRAND_NAME}`}</title>
      <PanoramaBanner>
        <h1
          tabIndex={-1}
          className={cn(
            "text-title text-balance break-words max-[580px]:text-[22px]",
            headingFocusClass,
          )}
        >
          {t`Network overview`}
        </h1>
        {(loading || serverLabel !== undefined || nodeLabel !== undefined) && (
          <div className="mt-2 flex items-baseline gap-2 text-sm leading-5 font-medium text-foreground sm:text-base">
            {showAllClear && (
              <span
                aria-hidden="true"
                data-dashboard-all-clear=""
                className="size-[7px] shrink-0 rounded-full bg-success"
              />
            )}
            {loading ? (
              <p role="status">{t`Loading the overview…`}</p>
            ) : (
              <p className="flex flex-wrap gap-x-2 gap-y-0.5 tabular-nums max-[1100px]:flex-col">
                {serverLabel !== undefined && (
                  <span data-widget="servers-count">{serverLabel}</span>
                )}
                {serverLabel !== undefined && nodeLabel !== undefined && (
                  <span aria-hidden="true" className="max-[1100px]:hidden">
                    ·
                  </span>
                )}
                {nodeLabel !== undefined && <span data-widget="nodes-count">{nodeLabel}</span>}
              </p>
            )}
          </div>
        )}
        {canCreate && (
          <Link
            to="/admin/servers/new"
            className={cn(buttonVariants(), "mt-5 h-10 gap-2 px-4 pointer-coarse:h-11")}
          >
            <PlusIcon aria-hidden="true" />
            {t`Create server`}
          </Link>
        )}
        {children}
      </PanoramaBanner>
    </div>
  );
}
