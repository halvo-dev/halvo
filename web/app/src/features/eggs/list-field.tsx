// An editable, reorderable list (images, argv elements, variables, …). Every
// action is a real button with a name that says which entry it acts on, and
// focus follows the entry after a move, removal or addition (AC-35, AC-39).
import { useLingui } from "@lingui/react/macro";
import { ArrowDownIcon, ArrowUpIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { type ReactNode, useEffect, useRef } from "react";
import { Button } from "@/components/ui/button";
import { type Item, keyed, moveItem } from "@/features/eggs/egg-model";
import { useField } from "@/features/eggs/form-fields";
import { cn } from "@/lib/utils";

type FocusTarget = { key: string; part: "up" | "down" | "first" } | { key: "add"; part: "add" };

const FOCUSABLE = "input, select, textarea, button";

export function ListField<T>({
  legend,
  description,
  pointer,
  items,
  onChange,
  create,
  itemName,
  addLabel,
  renderItem,
  itemTitle,
  max,
  min = 0,
  layout = "inline",
  hideLegend = false,
  framed = false,
}: {
  legend: string;
  description?: ReactNode;
  pointer: string;
  items: readonly Item<T>[];
  onChange: (items: Item<T>[]) => void;
  create: () => T;
  /** "argument 2": names the entry in button labels, 1-based. */
  itemName: (position: number) => string;
  addLabel: string;
  renderItem: (item: Item<T>, index: number, update: (value: T) => void) => ReactNode;
  /** What a block entry is about (its key), beside "variable 2" in its head. */
  itemTitle?: (item: Item<T>) => string;
  max: number;
  min?: number;
  layout?: "inline" | "block";
  /** The section title above says the same: the legend is for assistive technology only. */
  hideLegend?: boolean;
  /** A block list inside a block entry: a frame per entry; the outer list has hairlines only. */
  framed?: boolean;
}) {
  const { t } = useLingui();
  const { error, errorId, id } = useField(pointer);
  const descriptionId = `${id}-description`;
  const describedBy = [
    description !== undefined ? descriptionId : "",
    error !== undefined ? errorId : "",
  ].filter(Boolean);
  const refs = useRef(new Map<string, HTMLElement>());
  const addRef = useRef<HTMLButtonElement>(null);
  const pendingFocus = useRef<FocusTarget | undefined>(undefined);

  useEffect(() => {
    const target = pendingFocus.current;
    if (target === undefined) return;
    pendingFocus.current = undefined;
    if (target.part === "add") {
      addRef.current?.focus();
      return;
    }
    const element = refs.current.get(target.key);
    if (element === undefined) return;
    const control =
      target.part === "first"
        ? element.querySelector<HTMLElement>(FOCUSABLE)
        : element.querySelector<HTMLElement>(`[data-list-action="${target.part}"]:not(:disabled)`);
    (control ?? element.querySelector<HTMLElement>("[data-list-action]:not(:disabled)"))?.focus();
  });

  function update(index: number, value: T) {
    onChange(items.map((item, i) => (i === index ? { key: item.key, value } : item)));
  }

  function move(index: number, to: number, part: "up" | "down") {
    const item = items[index];
    if (item === undefined) return;
    pendingFocus.current = { key: item.key, part };
    onChange(moveItem(items, index, to));
  }

  function remove(index: number) {
    const next = items.filter((_, i) => i !== index);
    const neighbour = next[index] ?? next[index - 1];
    pendingFocus.current =
      neighbour !== undefined ? { key: neighbour.key, part: "first" } : { key: "add", part: "add" };
    onChange(next);
  }

  function add() {
    const [item] = keyed([create()]);
    if (item === undefined) return;
    pendingFocus.current = { key: item.key, part: "first" };
    onChange([...items, item]);
  }

  return (
    <fieldset
      className="flex min-w-0 flex-col gap-3"
      aria-describedby={describedBy.length > 0 ? describedBy.join(" ") : undefined}
    >
      <legend
        className={
          hideLegend
            ? "sr-only"
            : cn("text-sm leading-none font-medium", description === undefined ? "mb-3" : "mb-2")
        }
        id={`${id}-legend`}
      >
        {legend}
      </legend>
      {description !== undefined && (
        <p id={descriptionId} className="text-sm break-words text-muted-foreground">
          {description}
        </p>
      )}
      {error !== undefined && (
        <p id={errorId} className="text-sm text-destructive">
          {error}
        </p>
      )}
      {items.length > 0 && (
        <ol
          className={cn(
            "flex flex-col",
            layout === "inline" ? "gap-2 max-sm:gap-1" : framed ? "gap-3" : "gap-5",
          )}
        >
          {items.map((item, index) => {
            const name = itemName(index + 1);
            const toolbar = (
              <div
                className={cn(
                  "flex shrink-0 items-start gap-1",
                  // From sm on beside the input, below the height of its label.
                  layout === "inline" && "max-sm:absolute max-sm:end-0 max-sm:top-0 sm:mt-5.5",
                )}
              >
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  data-list-action="up"
                  disabled={index === 0}
                  onClick={() => move(index, index - 1, "up")}
                  aria-label={t`Move ${name} up`}
                  className="size-10"
                >
                  <ArrowUpIcon aria-hidden="true" />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  data-list-action="down"
                  disabled={index === items.length - 1}
                  onClick={() => move(index, index + 1, "down")}
                  aria-label={t`Move ${name} down`}
                  className="size-10"
                >
                  <ArrowDownIcon aria-hidden="true" />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  data-list-action="remove"
                  disabled={items.length <= min}
                  onClick={() => remove(index)}
                  aria-label={t`Remove ${name}`}
                  className="size-10"
                >
                  <Trash2Icon aria-hidden="true" />
                </Button>
              </div>
            );
            return (
              <li
                key={item.key}
                ref={(element) => {
                  if (element === null) refs.current.delete(item.key);
                  else refs.current.set(item.key, element);
                }}
                className={cn(
                  "min-w-0",
                  layout === "inline"
                    ? // On a phone the buttons stand on the line of the field's label:
                      // the field keeps the full width and no frame is needed.
                      "relative flex items-start gap-2 max-sm:[&_label]:flex max-sm:[&_label]:min-h-11 max-sm:[&_label]:items-center max-sm:[&_label]:pe-36"
                    : cn(
                        "flex flex-col gap-3",
                        framed
                          ? "rounded-lg border p-3"
                          : "border-t pt-4 first:border-t-0 first:pt-0",
                      ),
                )}
              >
                {layout === "block" ? (
                  <>
                    <div className="flex items-center justify-between gap-2">
                      <span className="flex min-w-0 flex-wrap items-baseline gap-x-2.5 text-sm break-words">
                        <span className="font-semibold capitalize">{name}</span>
                        {itemTitle !== undefined && itemTitle(item) !== "" && (
                          <span
                            translate="no"
                            className="font-mono text-xs break-all text-muted-foreground"
                          >
                            {itemTitle(item)}
                          </span>
                        )}
                      </span>
                      {toolbar}
                    </div>
                    {renderItem(item, index, (value) => update(index, value))}
                  </>
                ) : (
                  <>
                    <div className="min-w-0 flex-1">
                      {renderItem(item, index, (value) => update(index, value))}
                    </div>
                    {toolbar}
                  </>
                )}
              </li>
            );
          })}
        </ol>
      )}
      <div>
        <Button
          ref={addRef}
          type="button"
          variant="outline"
          disabled={items.length >= max}
          onClick={add}
        >
          <PlusIcon aria-hidden="true" />
          {addLabel}
        </Button>
      </div>
    </fieldset>
  );
}
