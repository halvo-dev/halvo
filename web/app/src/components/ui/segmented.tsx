// Alpenglow: the segmented control for two to five exclusive choices that stay
// visible (scope, table or cards, log level). Two forms with one look:
// `SegmentedControl` switches something on the page (buttons, `aria-pressed`),
// `SegmentedLinks` changes the URL (links, `aria-current`). Both are a named
// group. More than five choices, or several at once, are a select or filter
// chips. Segments wrap at narrow widths, so no choice is ever out of view.
import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

interface SegmentBase {
  /** The visible label; with `iconOnly` the accessible name and tooltip. */
  label: string;
  icon?: ReactNode;
  /** Show only the icon; `label` still names the segment. */
  iconOnly?: boolean;
}

export interface SegmentItem<T extends string> extends SegmentBase {
  value: T;
  disabled?: boolean;
}

/** What a link segment has to render: spread it onto the router `Link`. */
export interface SegmentLinkProps {
  className: string;
  children: ReactNode;
  "aria-current": "page" | undefined;
  "aria-label": string | undefined;
  title: string | undefined;
  "data-selected": "" | undefined;
}

export interface SegmentLinkItem extends SegmentBase {
  key: string;
  current: boolean;
  /**
   * Renders the link: `(props) => <Link to="/servers" search={…} {...props} />`.
   * Spread the props last, so `current` decides about `aria-current` and not
   * the router's own active match.
   */
  render: (props: SegmentLinkProps) => ReactNode;
}

const groupClass =
  "flex w-fit max-w-full min-w-0 flex-wrap items-center gap-[3px] rounded-lg border bg-background p-[3px]";

const segmentClass =
  "inline-flex min-h-8 min-w-8 items-center justify-center gap-2 rounded-md border border-transparent px-2.5 py-1 text-sm font-medium text-muted-foreground transition-colors select-none hover:text-foreground focus-visible:outline-offset-1 disabled:cursor-not-allowed disabled:opacity-55 pointer-coarse:min-h-11 pointer-coarse:min-w-11 data-selected:border-border-strong data-selected:bg-secondary data-selected:text-foreground motion-reduce:transition-none forced-colors:data-selected:forced-color-adjust-none forced-colors:data-selected:bg-[Highlight] forced-colors:data-selected:text-[HighlightText] [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4";

function SegmentContent({ item }: { item: SegmentBase }) {
  return (
    <>
      {item.icon !== undefined && (
        <span aria-hidden="true" className="inline-flex shrink-0">
          {item.icon}
        </span>
      )}
      {item.iconOnly !== true && <span className="min-w-0 break-words">{item.label}</span>}
    </>
  );
}

/** Exclusive choices that act on the page. */
export function SegmentedControl<T extends string>({
  label,
  items,
  value,
  onValueChange,
  className,
}: {
  /** Names the group, e.g. t`View`. */
  label: string;
  items: readonly SegmentItem<T>[];
  value: T;
  onValueChange: (value: T) => void;
  className?: string;
}) {
  return (
    <fieldset aria-label={label} data-slot="segmented" className={cn(groupClass, className)}>
      {items.map((item) => {
        const selected = item.value === value;
        return (
          <button
            key={item.value}
            type="button"
            aria-pressed={selected}
            aria-label={item.iconOnly === true ? item.label : undefined}
            title={item.iconOnly === true ? item.label : undefined}
            disabled={item.disabled}
            data-selected={selected ? "" : undefined}
            className={segmentClass}
            onClick={() => {
              if (!selected) onValueChange(item.value);
            }}
          >
            <SegmentContent item={item} />
          </button>
        );
      })}
    </fieldset>
  );
}

/** Exclusive choices that are places: each segment is a link. */
export function SegmentedLinks({
  label,
  items,
  className,
}: {
  label: string;
  items: readonly SegmentLinkItem[];
  className?: string;
}) {
  return (
    <fieldset aria-label={label} data-slot="segmented" className={cn(groupClass, className)}>
      {items.map((item) => (
        <SegmentLink key={item.key} item={item} />
      ))}
    </fieldset>
  );
}

function SegmentLink({ item }: { item: SegmentLinkItem }) {
  return item.render({
    className: segmentClass,
    children: <SegmentContent item={item} />,
    "aria-current": item.current ? "page" : undefined,
    "aria-label": item.iconOnly === true ? item.label : undefined,
    title: item.iconOnly === true ? item.label : undefined,
    "data-selected": item.current ? "" : undefined,
  });
}
