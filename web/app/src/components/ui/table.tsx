import type * as React from "react"
import { createContext, useContext, useEffect, useRef, useState } from "react"
import { cn } from "@/lib/utils"

// The one table. A framed sheet on the panel surface; quiet 13 px column
// heads on a faint band; hairline rows; numbers right-aligned in tabular
// figures (`numeric`; names and free text keep Inter's normal figures, whose
// hyphen is narrow); the row hover is the soft surface, never a colour.
// Density rule 4: 40 px rows with one line of text, 44 px on a coarse
// pointer; the first and last column keep the panel's inset (`table-inset`);
// `<TableHeader sticky>` keeps the column heads under the app header while the
// page scrolls.

/**
 * True inside a `TableFrame` that scrolls sideways. The frame is then a
 * scroll container (`overflow-x: auto` makes `overflow-y` auto as well), so a
 * sticky head would stick to the frame instead of the page: the frame never
 * scrolls vertically, and `top: --shell-top` would push the heads down over
 * the first rows. TASK-0311: `TableHeader sticky` reads this and stays in
 * place there (the frame's rows are all reachable by scrolling the page).
 */
const FrameScrollsSideways = createContext(false)

/**
 * True while the element scrolls sideways (its content is wider than it).
 * Without ResizeObserver (jsdom) it stays false.
 */
function useHorizontalOverflow(ref: React.RefObject<HTMLElement | null>): boolean {
  const [overflowing, setOverflowing] = useState(false)
  useEffect(() => {
    const element = ref.current
    if (element === null || typeof ResizeObserver !== "function") return
    const update = () => setOverflowing(element.scrollWidth > element.clientWidth + 1)
    const observer = new ResizeObserver(update)
    observer.observe(element)
    if (element.firstElementChild !== null) observer.observe(element.firstElementChild)
    update()
    return () => observer.disconnect()
  }, [ref])
  return overflowing
}

// MWG `responsive-table`: a frame that scrolls sideways is a keyboard stop
// (`tabIndex=0`), so the arrow keys scroll it in every engine; it takes the
// stop only while it overflows, so a table that fits adds no tab stop. Name
// the frame (`aria-label` or `aria-labelledby` of the caption) and it is a
// named region; a caller's own `tabIndex` wins.
// While the table fits, the frame clips instead of scrolling (`overflow:
// clip` is no scroll container; it rounds the head band and the last row's
// hover with the frame), so a sticky header sticks to the page; once
// it overflows it scrolls sideways and a sticky header turns static (see
// `FrameScrollsSideways`), so it scrolls with the page instead of covering rows.
// TASK-0338: the frame is `relative`, the containing block of absolutely
// positioned descendants (an `sr-only` column head or label). Otherwise they
// escape its clip and scroll box, and a cell past the frame's edge (a wide
// table at 320 px with Linux font metrics) widens the whole page.
function TableFrame({ className, tabIndex, ...props }: React.ComponentProps<"div">) {
  const ref = useRef<HTMLDivElement>(null)
  const overflowing = useHorizontalOverflow(ref)
  const named = props["aria-label"] !== undefined || props["aria-labelledby"] !== undefined
  return (
    <FrameScrollsSideways value={overflowing}>
      <div
        ref={ref}
        data-slot="table-frame"
        role={named ? "region" : undefined}
        tabIndex={tabIndex ?? (overflowing ? 0 : undefined)}
        data-overflowing={overflowing ? "" : undefined}
        className={cn(
          "relative overflow-clip rounded-xl border bg-card data-overflowing:overflow-x-auto",
          // WCAG 2.4.11 (TASK-0311): a control focused in the body scrolls into
          // view below a sticky head instead of under it.
          "[&_tbody_:is(a,button,input,select,textarea,[tabindex])]:scroll-mt-12",
          className
        )}
        {...props}
      />
    </FrameScrollsSideways>
  )
}

function Table({ className, ...props }: React.ComponentProps<"table">) {
  return (
    <table
      data-slot="table"
      className={cn("w-full border-collapse text-sm", className)}
      {...props}
    />
  )
}

/**
 * `sticky`: the column heads stay under the app header (`--shell-top`) while
 * a long table scrolls with the page (density rule 4). They need an opaque
 * surface then, so rows pass beneath them. Inside a frame that scrolls
 * sideways they stay in place instead (`FrameScrollsSideways`); callers need
 * no workaround class for that.
 */
function TableHeader({
  className,
  sticky: stickyProp,
  ...props
}: React.ComponentProps<"thead"> & { sticky?: boolean }) {
  const inScrollingFrame = useContext(FrameScrollsSideways)
  const sticky = (stickyProp ?? false) && !inScrollingFrame
  return (
    <thead
      data-slot="table-header"
      data-sticky={sticky ? "" : undefined}
      className={cn(
        // The band belongs to the head only: a row header in the body is a `th` too.
        "[&_th]:bg-subtle [&_tr]:border-b",
        sticky &&
          "[&_th]:sticky [&_th]:top-(--shell-top,0px) [&_th]:z-10 [&_th]:shadow-[inset_0_-1px_0_var(--border)]",
        className
      )}
      {...props}
    />
  )
}

function TableBody({ className, ...props }: React.ComponentProps<"tbody">) {
  return (
    <tbody
      data-slot="table-body"
      className={cn("[&_tr:last-child]:border-b-0", className)}
      {...props}
    />
  )
}

function TableRow({ className, ...props }: React.ComponentProps<"tr">) {
  return (
    <tr
      data-slot="table-row"
      className={cn(
        "border-b transition-colors hover:bg-secondary aria-selected:bg-primary/10",
        className
      )}
      {...props}
    />
  )
}

function TableHead({
  className,
  numeric: numericProp,
  ...props
}: React.ComponentProps<"th"> & { numeric?: boolean }) {
  const numeric = numericProp ?? false;
  return (
    <th
      data-slot="table-head"
      className={cn(
        "table-inset py-2.5 text-left align-middle text-[13px] leading-5 font-medium whitespace-nowrap text-muted-foreground",
        numeric && "text-right tabular-nums",
        className
      )}
      {...props}
    />
  )
}

function TableCell({
  className,
  numeric: numericProp,
  ...props
}: React.ComponentProps<"td"> & { numeric?: boolean }) {
  const numeric = numericProp ?? false;
  return (
    <td
      data-slot="table-cell"
      className={cn(
        "table-inset align-middle",
        numeric && "text-right whitespace-nowrap tabular-nums",
        className
      )}
      {...props}
    />
  )
}

function TableCaption({ className, ...props }: React.ComponentProps<"caption">) {
  return (
    <caption
      data-slot="table-caption"
      className={cn("mt-3 text-xs text-muted-foreground", className)}
      {...props}
    />
  )
}

/**
 * TASK-0311: the stacked layout of a row table (MWG `responsive-table`), as
 * the backup tables use it (TASK-0290/0306). Wrap the `TableFrame` in an
 * element with `stackedTable.container`; below 48 rem of its width the head
 * row is hidden, each row becomes a two-column grid and every cell names its
 * column through `data-label`. `wide` cells take both columns. The padding is the
 * row's: the taller cells of a touch screen (`TableCell`) do not add to it.
 */
const stackedTable = {
  container: "@container/rows min-w-0",
  table: "@max-3xl/rows:block",
  head: "@max-3xl/rows:hidden",
  body: "@max-3xl/rows:block",
  row: "@max-3xl/rows:grid @max-3xl/rows:grid-cols-2 @max-3xl/rows:gap-x-4 @max-3xl/rows:gap-y-2.5 @max-3xl/rows:px-4 @max-3xl/rows:py-3.5",
  cell: "@max-3xl/rows:block @max-3xl/rows:min-w-0 @max-3xl/rows:p-0 pointer-coarse:@max-3xl/rows:p-0 @max-3xl/rows:text-left @max-3xl/rows:whitespace-normal @max-3xl/rows:before:block @max-3xl/rows:before:text-xs @max-3xl/rows:before:font-normal @max-3xl/rows:before:text-muted-foreground @max-3xl/rows:before:content-[attr(data-label)]",
  wide: "@max-3xl/rows:col-span-2",
  /** The actions cell: shrinks to its buttons in the table, full width when stacked. */
  actions: "w-0 py-1.5 @max-3xl/rows:w-auto",
  /** Details and the row menu end at the right edge; a page may set
   * `@max-3xl/rows:mr-auto` on a visible main action. */
  actionsRow: "flex items-center justify-end gap-1",
  /** The expansion row under an item; it starts where the first column does. */
  details: "bg-subtle hover:bg-subtle @max-3xl/rows:block",
  detailsCell: "pt-3 pb-4 @max-3xl/rows:block @max-3xl/rows:px-4",
  /** The details toggle: an icon button that shows its label when stacked. */
  toggle: "size-10 @max-3xl/rows:w-auto @max-3xl/rows:gap-1.5 @max-3xl/rows:px-2.5",
  toggleLabel: "hidden @max-3xl/rows:inline",
} as const

export {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
  stackedTable,
}
