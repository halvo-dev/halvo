import { createFileRoute } from "@tanstack/react-router";
import { prefetchServer } from "@/features/servers/server-queries";
import { SettingsPage } from "@/features/settings/settings-page";

export const Route = createFileRoute("/_app/servers/$serverId/settings")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function SettingsPageRoute() {
    const { serverId } = Route.useParams();
    return <SettingsPage serverId={serverId} />;
  },
});
