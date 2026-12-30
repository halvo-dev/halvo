// Why an egg was not saved that needs a newer daemon (SPEC-0002 D63, D68): the panel
// names one server whose node cannot run it. It gives the ID; the name is looked up
// here, for admins who may see servers. The refusal lists everything that needs such a
// daemon, not what this egg uses, so the text names no reason.
import { Trans } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { eggKeys } from "@/features/eggs/egg-queries";
import { api, unwrap } from "@/lib/api";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

export function NodeTooOld({ serverId }: { serverId: string }) {
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.servers.read");
  const query = useQuery({
    queryKey: eggKeys.serverName(serverId),
    // Only the name: the record holds hidden variable values (S-13).
    queryFn: async () => {
      const { server } = await unwrap(
        api.GET("/api/application/servers/{server_id}", {
          params: { path: { server_id: serverId } },
        }),
      );
      return server.name;
    },
    enabled: allowed,
    retry: false,
  });
  const name = query.data ?? serverId;
  const server = allowed ? (
    <Link
      to="/admin/servers/$serverId"
      params={{ serverId }}
      className="font-medium break-words underline underline-offset-3"
    >
      {name}
    </Link>
  ) : (
    <span className="font-medium break-all">{name}</span>
  );
  return (
    <Trans>
      Nothing was saved. The egg uses something that the daemon on the node of the server {server}{" "}
      does not support yet. Update that node, then save again.
    </Trans>
  );
}
