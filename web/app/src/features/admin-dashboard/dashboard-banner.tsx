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
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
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

/** The counts of somebody who administers nothing are about their servers, not the network. */
function useOwnServersLabel(own: Schemas["ServerStateCounts"] | undefined) {
  const { t } = useLingui();
  const n = useNumber();
  if (own === undefined) return undefined;
  if (own.total === 0) return t`You have no servers yet`;
  if (own.total > 1) return t`${n(own.running)} of your ${n(own.total)} servers running`;
  if (own.running === 1) return t`Your server is running`;
  return own.unknown === 1 ? t`The state of your server is unknown` : t`Your server is not running`;
}

export function DashboardBanner({
  data,
  own,
  loading,
  canCreate,
  showAllClear,
  children,
}: {
  data: Dashboard | undefined;
  /** The caller's own and shared servers, for callers without any admin right. */
  own?: Schemas["ServerStateCounts"] | undefined;
  loading: boolean;
  canCreate: boolean;
  showAllClear: boolean;
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const n = useNumber();
  const user = useCurrentUser();
  const ownLabel = useOwnServersLabel(own);
  // Two counts stand below each other on narrow screens; the loading line keeps their place.
  const twoCounts = canPerform(user, "admin.servers.read") && canPerform(user, "admin.nodes.read");
  const servers = data?.servers;
  const nodes = data?.nodes;
  const serverLabel =
    servers === undefined
      ? ownLabel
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
            // White and larger than the other titles: it stands on the picture, not on the page.
            "text-[clamp(1.75rem,2.4vw,2.5rem)] leading-tight font-bold tracking-[-0.04em] text-balance break-words text-white max-[580px]:text-[1.375rem]",
            headingFocusClass,
          )}
        >
          {t`Network overview`}
        </h1>
        {(loading || serverLabel !== undefined || nodeLabel !== undefined) && (
          <div className="mt-2.5 flex items-baseline gap-2 text-sm leading-5 font-medium text-foreground sm:text-base">
            {showAllClear && (
              <span
                aria-hidden="true"
                data-dashboard-all-clear=""
                className="size-[7px] shrink-0 rounded-full bg-success"
              />
            )}
            {loading ? (
              <p role="status" className={cn(twoCounts && "max-[1100px]:min-h-[42px]")}>
                {t`Loading the overview…`}
              </p>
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
