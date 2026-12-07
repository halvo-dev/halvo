import { createFileRoute } from "@tanstack/react-router";
import { NewTransferBatchPage } from "@/features/transfers/transfer-pages";

export const Route = createFileRoute("/_app/admin/transfers/new")({
  component: NewTransferBatchPage,
});
