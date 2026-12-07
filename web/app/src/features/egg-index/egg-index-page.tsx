// `/admin/egg-index` (SPEC-0012 AC-08, D24; P-EGG-06; TASK-0118).
import { Trans, useLingui } from "@lingui/react/macro";
import { Link } from "@tanstack/react-router";
import { PageHeader } from "@/components/layout/page-header";
import { NoAccess } from "@/features/admin/admin-ui";
import { EggIndexSources, IndexEggList } from "@/features/egg-index/egg-index";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function EggIndexPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  const canManage = canPerform(user, "admin.eggs.manage");
  return (
    <>
      <PageHeader
        title={t`Egg index`}
        description={
          <Trans>
            Ready-made eggs from Halvo's signed index and other sources.{" "}
            <Link to="/admin/eggs" className="underline underline-offset-3">
              Back to the eggs
            </Link>
          </Trans>
        }
      />
      {canPerform(user, "admin.eggs.read") ? (
        // TASK-0304 (density rule 3): the eggs fill the main column, the
        // sources are a rail beside them from 1280 px.
        <div className="grid min-w-0 gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(20rem,24rem)] xl:items-start">
          <IndexEggList canManage={canManage} />
          <EggIndexSources canManage={canManage} />
        </div>
      ) : (
        <NoAccess>
          <Trans>You do not have permission to see the egg index.</Trans>
        </NoAccess>
      )}
    </>
  );
}
