import { createFileRoute } from "@tanstack/react-router";
import { SchedulesPage } from "@/features/schedules/schedules-page";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/schedules")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  component: function SchedulesPageRoute() {
    const { serverId } = Route.useParams();
    return <SchedulesPage serverId={serverId} />;
  },
});
