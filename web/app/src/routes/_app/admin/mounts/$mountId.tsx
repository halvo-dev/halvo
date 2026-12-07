import { createFileRoute } from "@tanstack/react-router";
import { MountPage } from "@/features/mounts/mount-pages";

export const Route = createFileRoute("/_app/admin/mounts/$mountId")({
  component: function MountRoute() {
    const { mountId } = Route.useParams();
    return <MountPage key={mountId} mountId={mountId} />;
  },
});
