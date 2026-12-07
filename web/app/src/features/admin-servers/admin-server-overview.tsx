// TASK-0293 (page audit P-10), TASK-0435: the admin facts of a server in its
// settings tab. Where the server runs (node, address), whose it is (owner),
// what it runs (egg, install state). Usage against the limits is on the
// overview tab's meters. Raw IDs stay out of sight.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { userKeys } from "@/features/admin-users/user-queries";
import { PreviewSection } from "@/features/eggs/egg-preview";
import { eggQueryOptions } from "@/features/eggs/egg-queries";
import { nodeQueryOptions } from "@/features/nodes/node-queries";
import { useInstallStateLabel } from "@/features/servers/install-state-badge";
import { NoValue } from "@/features/servers/server-usage";
import { type AdminServer, api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const linkClass =
  "rounded-sm font-medium break-words text-primary hover:underline hover:underline-offset-4 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <dt className="text-xs text-muted-foreground">{term}</dt>
      <dd className="min-w-0 text-sm break-words">{children}</dd>
    </div>
  );
}

export function AdminServerOverview({ admin }: { admin: AdminServer }) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const stateLabel = useInstallStateLabel();
  const server = admin.server;
  // Review S1: the key must be held on this server's node.
  const canNodes = canPerform(user, "admin.nodes.read", server);
  const node = useQuery({ ...nodeQueryOptions(server.node_id), enabled: canNodes });
  const canUsers = canPerform(user, "admin.users.read");
  const owner = useQuery({
    queryKey: [...userKeys.detail(server.owner_id), "owner-name"] as const,
    queryFn: () =>
      unwrap(
        api.GET("/api/application/users/{user_id}", {
          params: { path: { user_id: server.owner_id } },
        }),
      ),
    enabled: canUsers,
    retry: false,
    staleTime: 60_000,
  });
  const nodeName = node.data?.name;

  return (
    <div data-admin-server-overview="" className="flex min-w-0 flex-col">
      <PreviewSection title={t`Placement and ownership`}>
        <dl className="grid min-w-0 grid-cols-1 gap-x-6 gap-y-4 min-[360px]:grid-cols-2 xl:grid-cols-3">
          <Fact term={t`Node`}>
            {canNodes ? (
              <Link
                to="/admin/nodes/$nodeId"
                params={{ nodeId: server.node_id }}
                className={linkClass}
              >
                {nodeName !== undefined ? (
                  <span className="font-mono" translate="no">
                    {nodeName}
                  </span>
                ) : (
                  <Trans>Open node</Trans>
                )}
              </Link>
            ) : (
              <span className="text-muted-foreground">
                {server.node_online ? t`Online` : t`Offline`}
              </span>
            )}
            {canNodes && (
              <span className="block text-xs text-muted-foreground">
                {server.node_online ? t`Online` : t`Offline`}
              </span>
            )}
          </Fact>
          <Fact term={t`Owner`}>
            {canUsers ? (
              <Link
                to="/admin/users/$userId"
                params={{ userId: server.owner_id }}
                className={linkClass}
              >
                {owner.data !== undefined ? owner.data.username : <Trans>Open user account</Trans>}
              </Link>
            ) : (
              <span className="text-muted-foreground">
                <Trans>Only visible with access to users</Trans>
              </span>
            )}
          </Fact>
          <Fact term={t`Egg`}>
            {server.egg_id !== undefined && canPerform(user, "admin.eggs.read") ? (
              <Link to="/admin/eggs/$eggId" params={{ eggId: server.egg_id }} className={linkClass}>
                <EggName eggId={server.egg_id} />
              </Link>
            ) : (
              <NoValue />
            )}
            {server.image_label !== undefined && (
              <span className="block text-xs text-muted-foreground">{server.image_label}</span>
            )}
          </Fact>
          <Fact term={t`Startup command`}>{server.startup_label ?? <NoValue />}</Fact>
          <Fact term={t`Container port`}>{server.container_port ?? <NoValue />}</Fact>
          <Fact term={t`Installation`}>{stateLabel(admin.install.state)}</Fact>
          <Fact term={t`External ID`}>
            {(admin.external_id ?? null) !== null ? (
              <span className="font-mono text-[0.8125rem] break-all" translate="no">
                {admin.external_id}
              </span>
            ) : (
              <NoValue />
            )}
          </Fact>
        </dl>
      </PreviewSection>
    </div>
  );
}

/** The egg's name from the shared egg query (admin.eggs.read). */
function EggName({ eggId }: { eggId: string }) {
  const egg = useQuery(eggQueryOptions(eggId));
  if (egg.data !== undefined) return <>{egg.data.definition.name}</>;
  return <Trans>Open egg</Trans>;
}
