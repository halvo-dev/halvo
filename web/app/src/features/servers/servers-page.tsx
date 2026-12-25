import { Trans, useLingui } from "@lingui/react/macro";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { PlusIcon } from "lucide-react";
import { useMinuteNow } from "@/components/incident-callout";
import { PageHeader } from "@/components/layout/page-header";
import { buttonVariants } from "@/components/ui/button";
import {
  SinceLastVisitError,
  SinceLastVisitLine,
  useAdminLanding,
  useSinceLastVisit,
} from "@/features/account/since-last-visit";
import { ServerList } from "@/features/servers/server-list";
import { compactServerListSearch } from "@/features/servers/server-list-search";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function ServersPage() {
  const { t } = useLingui();
  const user = useCurrentUser();
  // TASK-0455 (SPEC-0015 D37): without admin rights this is the landing page,
  // so the since-last-visit line stands under the scope line here.
  const visit = useSinceLastVisit(useAdminLanding() === false);
  const now = useMinuteNow();
  // TASK-0587: the tab and the search are the route's search params.
  const search = useSearch({ from: "/_app/servers/" });
  const navigate = useNavigate();
  return (
    <>
      <PageHeader
        title={t`Servers`}
        description={
          <>
            {/* Narrow on phones, so the action keeps its place beside the title. */}
            <span className="block max-sm:max-w-40">
              <Trans>Your own servers and those shared with you.</Trans>
            </span>
            {(visit.status === "loading" || visit.status === "ready") && (
              <span className="mt-0.5 block">
                <SinceLastVisitLine visit={visit} now={now} />
              </span>
            )}
          </>
        }
        action={
          canPerform(user, "admin.servers.create") ? (
            <Link to="/admin/servers/new" className={buttonVariants()}>
              <PlusIcon aria-hidden="true" />
              <Trans>Create server</Trans>
            </Link>
          ) : undefined
        }
      />
      {visit.status === "error" && <SinceLastVisitError visit={visit} className="mb-4" />}
      <ServerList
        search={search}
        onSearch={(next) =>
          void navigate({
            to: "/servers",
            search: compactServerListSearch(next),
            replace: true,
            resetScroll: false,
          })
        }
      />
    </>
  );
}
