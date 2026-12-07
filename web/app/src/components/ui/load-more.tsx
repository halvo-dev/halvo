// Pagination of a list (TASK-0314, docs/design/patterns.md "Pagination"):
// one outline button under the list, "Load more {things}" while the panel has
// another page, "Loading…" while it fetches. It stays focusable while it loads
// (`aria-disabled`, not `disabled`), so the keyboard focus does not drop to the
// page; a failure is shown by the caller under the button with `role="alert"`.
// "Show more" is only for revealing rows that are already loaded.
import { useLingui } from "@lingui/react/macro";
import type { ReactNode, Ref } from "react";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

export function LoadMoreButton({
  pending,
  onLoad,
  children,
  className,
  ref,
}: {
  /** True while the next page is being fetched. */
  pending: boolean;
  onLoad: () => unknown;
  /** "Load more {things}". */
  children: ReactNode;
  className?: string;
  /** For a caller that moves the focus around the list (the notification panel). */
  ref?: Ref<HTMLButtonElement>;
}) {
  const { t } = useLingui();
  return (
    <Button
      ref={ref}
      type="button"
      variant="outline"
      className={cn("w-fit self-start", className)}
      aria-disabled={pending}
      data-load-more=""
      onClick={() => {
        if (!pending) void onLoad();
      }}
    >
      {pending ? t`Loading…` : children}
    </Button>
  );
}
