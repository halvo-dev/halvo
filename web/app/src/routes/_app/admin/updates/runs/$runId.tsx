import { createFileRoute } from "@tanstack/react-router";
import { UpdateRunPage } from "@/features/updates/update-run";

export const Route = createFileRoute("/_app/admin/updates/runs/$runId")({
  component: function UpdateRunRoute() {
    const { runId } = Route.useParams();
    return <UpdateRunPage runId={runId} />;
  },
});
