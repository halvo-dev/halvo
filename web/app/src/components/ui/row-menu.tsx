// The row menu of a table or list (TASK-0314, docs/design/patterns.md "Table
// row and row actions"): a 40 px ghost button (`dense`: 32 px, 44 px on a
// coarse pointer, for the file list's 36 px rows) with the vertical ellipsis at the
// end of the row, named "Actions for {row}" (or "More actions for {row}" next
// to a visible primary row action), and the menu aligned to its end. Base UI
// Menu: Enter, Space and ArrowDown open it, arrows move, Escape closes and
// returns the focus to the button. A dialog opened from an item passes
// `triggerRef` as its `finalFocus`, so the focus comes back here.
import { EllipsisVerticalIcon } from "lucide-react";
import type { ReactNode, Ref } from "react";
import { buttonVariants } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";

export function RowMenu({
  label,
  triggerRef,
  contentClassName,
  dense,
  children,
}: {
  /** The accessible name, e.g. t`Actions for ${name}`. */
  label: string;
  triggerRef?: Ref<HTMLButtonElement>;
  /** Width limits for long item labels. */
  contentClassName?: string;
  /** For dense lists with 36 px rows (the file browser). */
  dense?: boolean;
  children: ReactNode;
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        ref={triggerRef}
        className={cn(buttonVariants({ variant: "ghost", size: "icon" }), dense === true ? "pointer-coarse:size-11" : "size-10")}
        aria-label={label}
        data-row-menu=""
      >
        <EllipsisVerticalIcon aria-hidden="true" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className={cn("w-auto min-w-52", contentClassName)}>
        {children}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
