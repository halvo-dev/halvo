import { createFileRoute } from "@tanstack/react-router";
import { TransfersPage } from "@/features/transfers/transfer-pages";
import type { TransferListFilter } from "@/features/transfers/transfer-queries";
import { parseTransferFilter } from "@/features/transfers/transfer-search";

/** `?state=` picks the list filter (SPEC-0011 AC-07); "active" by default. */
export const Route = createFileRoute("/_app/admin/transfers/")({
  validateSearch: (search: Record<string, unknown>): { state?: TransferListFilter } => {
    const state = parseTransferFilter(search.state);
    return state === "active" ? {} : { state };
  },
  component: function TransfersRoute() {
    const { state } = Route.useSearch();
    const navigate = Route.useNavigate();
    return (
      <TransfersPage
        filter={state ?? "active"}
        onFilter={(next) =>
          void navigate({ search: next === "active" ? {} : { state: next }, replace: true })
        }
      />
    );
  },
});
