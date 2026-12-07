// The admin banner of SPEC-0012 D9 (P-UI-16; TASK-0118): admins who may read
// updates see a new version and a failed rollback on every page, linking to
// `/admin/updates`. It reads the stored check result only (never fetches).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowUpCircleIcon, CircleXIcon, TriangleAlertIcon } from "lucide-react";
import { useEffect, useSyncExternalStore } from "react";
import { heldRun, rollbackFailedRun } from "@/features/updates/update-model";
import { updatesQueryOptions } from "@/features/updates/update-queries";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

/** The banner reads the overview at most every five minutes. */
const BANNER_STALE_MS = 5 * 60_000;

// The update pages show everything the banner says; while one is open the
// banner stays away. A tiny store instead of the router location: the banner
// must not re-render on every navigation (a sign-out clears the cache first).
let updatePagesOpen = 0;
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};
const onUpdatePage = () => updatePagesOpen > 0;

/** Called by the update pages: hides the banner while they are mounted. */
export function useHideUpdateBanner(): void {
  useEffect(() => {
    updatePagesOpen += 1;
    for (const listener of listeners) listener();
    return () => {
      updatePagesOpen -= 1;
      for (const listener of listeners) listener();
    };
  }, []);
}

export function UpdateBanner() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const hidden = useSyncExternalStore(subscribe, onUpdatePage, onUpdatePage);
  const allowed = canPerform(user, "admin.updates.read");
  const overview = useQuery({
    ...updatesQueryOptions,
    enabled: allowed,
    staleTime: BANNER_STALE_MS,
  });
  if (!allowed || overview.data === undefined || hidden) {
    return null;
  }
  const failed = rollbackFailedRun(overview.data);
  // TASK-0329: a held update is a decision, not a failure (warning tone).
  const held = failed === undefined ? heldRun(overview.data) : undefined;
  const available = overview.data.available;
  if (failed === undefined && held === undefined && available === null) return null;
  const version = available?.version ?? "";
  return (
    <aside
      aria-label={t`Update notice`}
      className={cn(
        "mb-6 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 rounded-lg border px-4 py-3 text-sm",
        failed !== undefined
          ? "border-destructive/50 bg-destructive/10 text-destructive"
          : held !== undefined
            ? "border-warning-solid/50 bg-warning-soft text-foreground"
            : "border-info-solid/35 bg-info-soft text-foreground",
      )}
      data-banner={
        failed !== undefined
          ? "update-rollback-failed"
          : held !== undefined
            ? "update-held"
            : "update-available"
      }
    >
      {failed !== undefined ? (
        <>
          <CircleXIcon aria-hidden="true" className="size-4 shrink-0" />
          <span className="min-w-0 break-words">
            <Trans>An update and its rollback failed. The panel needs attention.</Trans>
          </span>
        </>
      ) : held !== undefined ? (
        <>
          <TriangleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-warning" />
          <span className="min-w-0 break-words">
            <Trans>An update is held and needs your decision. Maintenance mode is on.</Trans>
          </span>
        </>
      ) : (
        <>
          <ArrowUpCircleIcon aria-hidden="true" className="size-4 shrink-0" />
          <span className="min-w-0 break-words">
            <Trans>Halvo {version} is available.</Trans>
          </span>
        </>
      )}
      <Link
        to="/admin/updates"
        className="inline-flex min-h-6 items-center font-medium underline underline-offset-3"
      >
        <Trans>Open updates</Trans>
      </Link>
    </aside>
  );
}
