import { createFileRoute } from "@tanstack/react-router";
import { FilesPage } from "@/features/files/files-page";
import { validatePathSearch } from "@/features/files/paths";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/files/")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  validateSearch: validatePathSearch,
  component: function FilesRoute() {
    const { serverId } = Route.useParams();
    const { path } = Route.useSearch();
    return <FilesPage serverId={serverId} path={path} />;
  },
});
