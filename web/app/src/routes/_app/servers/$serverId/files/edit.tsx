import { createFileRoute } from "@tanstack/react-router";
import { EditorPage } from "@/features/files/editor-page";
import { validatePathSearch } from "@/features/files/paths";
import { prefetchServer } from "@/features/servers/server-queries";

export const Route = createFileRoute("/_app/servers/$serverId/files/edit")({
  loader: ({ context, params }) => prefetchServer(context.queryClient, params.serverId),
  validateSearch: validatePathSearch,
  component: function EditRoute() {
    const { serverId } = Route.useParams();
    const { path } = Route.useSearch();
    return <EditorPage serverId={serverId} path={path} />;
  },
});
