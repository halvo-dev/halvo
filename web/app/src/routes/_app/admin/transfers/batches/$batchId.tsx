import { createFileRoute } from "@tanstack/react-router";
import { TransferBatchPage } from "@/features/transfers/transfer-pages";

export const Route = createFileRoute("/_app/admin/transfers/batches/$batchId")({
  component: function TransferBatchRoute() {
    const { batchId } = Route.useParams();
    return <TransferBatchPage key={batchId} batchId={batchId} />;
  },
});
