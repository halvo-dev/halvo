import { createFileRoute } from "@tanstack/react-router";
import { prefetchServer } from "@/features/servers/server-queries";
import { SubusersPage } from "@/features/subusers/subusers-page";

export const Route = createFileRoute("/_app/servers/$serverId/subusers")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function SubusersPageRoute() {
    const { serverId } = Route.useParams();
    return <SubusersPage serverId={serverId} />;
  },
});
