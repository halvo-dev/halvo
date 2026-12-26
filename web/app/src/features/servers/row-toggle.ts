import { stackedTable } from "@/components/ui/table";

/**
 * The details toggle of a stacked row. In the narrowest rows (a 320 px screen)
 * the main action, the labelled toggle and the row menu do not fit side by
 * side: the toggle is its chevron alone there, its accessible name stays.
 */
export const rowToggle = {
  button: `${stackedTable.toggle} @max-[19.5rem]/rows:w-10 @max-[19.5rem]/rows:px-0 pointer-coarse:@max-[19.5rem]/rows:w-11`,
  /** The row's main action stands on the left of a stacked row, the rest on the right. */
  mainAction: "@max-3xl/rows:mr-auto",
  label: "hidden @min-[19.5rem]/rows:@max-3xl/rows:inline",
};
