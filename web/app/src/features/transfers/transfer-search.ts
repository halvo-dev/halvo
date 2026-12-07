// `?state=` of the admin transfer list (SPEC-0011 AC-07). The route's
// `validateSearch` stays in the entry chunk, so this module has no runtime
// imports (audit WEB-10).
import type { TransferListFilter } from "@/features/transfers/transfer-queries";

export const TRANSFER_FILTERS: readonly TransferListFilter[] = [
  "active",
  "all",
  "failed",
  "commit_failed",
  "canceled",
  "reverted",
  "done",
];

export function parseTransferFilter(value: unknown): TransferListFilter {
  return TRANSFER_FILTERS.find((filter) => filter === value) ?? "active";
}
