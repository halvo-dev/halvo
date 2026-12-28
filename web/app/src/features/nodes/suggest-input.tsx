// TASK-0596: a text field with suggestions. The text is free, a suggestion only
// fills it in (Base UI Autocomplete: arrow keys, Enter, Escape, `combobox` with
// a listbox). A suggestion may carry a note, for example that an address already
// has ports; the notes are searched too.
import { Autocomplete } from "@base-ui/react/autocomplete";
import { ChevronDownIcon } from "lucide-react";
import { type ComponentProps, type RefObject, useRef, useState } from "react";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";

export interface Suggestion {
  value: string;
  /** Beside the value, e.g. the interface of an address. */
  note?: string | undefined;
  /** Something that speaks against it, e.g. that it already has ports. */
  warning?: string | undefined;
  /** What a search matches besides value and notes. */
  search?: string | undefined;
}

function contains(item: Suggestion, query: string): boolean {
  const wanted = query.trim().toLowerCase();
  return [item.value, item.note, item.warning].some(
    (text) => text?.toLowerCase().includes(wanted) === true,
  );
}

export function SuggestInput({
  suggestions,
  value,
  onChange,
  matches,
  triggerLabel,
  readOnly,
  className,
  inputRef,
  ...props
}: {
  suggestions: readonly Suggestion[];
  value: string;
  onChange: (value: string) => void;
  /** Whether a suggestion fits the text; by default value or notes contain it. */
  matches?: (item: Suggestion, query: string) => boolean;
  /** The name of the button that opens the whole list. */
  triggerLabel: string;
  readOnly?: boolean | undefined;
  inputRef?: RefObject<HTMLInputElement | null>;
} & Omit<ComponentProps<"input">, "value" | "onChange" | "ref">) {
  // The list opens beside the field, not in the app's shared portal: inside a
  // modal dialog everything outside the dialog is inert.
  const container = useRef<HTMLDivElement>(null);
  const fits = matches ?? contains;
  const offered = suggestions.length > 0 && readOnly !== true;
  // A complete value still shows the other suggestions.
  const query = value.trim();
  const shown = suggestions.some((item) => item.value === query)
    ? suggestions
    : suggestions.filter((item) => fits(item, query));
  // An open list hides the rest of the page from assistive technology, so it is
  // open only while it has something to show.
  const [wanted, setWanted] = useState(false);
  return (
    <div ref={container} className="relative min-w-0">
      <Autocomplete.Root
        items={suggestions}
        value={value}
        onValueChange={(next, details) => {
          // Escape closes the list; with a closed list Base UI would empty the field.
          if (details.reason !== "escape-key") onChange(next);
        }}
        itemToStringValue={(item: Suggestion) => item.value}
        filteredItems={shown}
        open={wanted && offered && shown.length > 0}
        onOpenChange={setWanted}
        openOnInputClick={offered}
        readOnly={readOnly ?? false}
      >
        <Autocomplete.InputGroup className="relative flex min-w-0">
          <Autocomplete.Input
            render={
              <Input
                className={cn(
                  "font-mono read-only:bg-muted dark:read-only:bg-muted",
                  offered && "pe-10 rtl:ps-10 rtl:pe-3",
                  className,
                )}
              />
            }
            // The label of the field is outside the open list, thus hidden with the rest of
            // the page; named by ID it still counts.
            {...(props.id !== undefined ? { "aria-labelledby": `${props.id}-label` } : {})}
            {...props}
            ref={inputRef}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            translate="no"
          />
          {offered && (
            <Autocomplete.Trigger
              aria-label={triggerLabel}
              className="absolute inset-y-0 end-0 flex w-10 items-center justify-center rounded-e-md text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
            >
              <ChevronDownIcon aria-hidden="true" className="size-4" />
            </Autocomplete.Trigger>
          )}
        </Autocomplete.InputGroup>
        {offered && (
          <Autocomplete.Portal container={container}>
            <Autocomplete.Positioner
              positionMethod="fixed"
              className="z-50 outline-none"
              sideOffset={4}
            >
              <Autocomplete.Popup className="w-(--anchor-width) max-w-(--available-width) min-w-0 rounded-lg border bg-popover text-popover-foreground shadow-md data-empty:hidden">
                <Autocomplete.List className="max-h-[min(16rem,var(--available-height))] overflow-y-auto overscroll-contain py-1 outline-none data-empty:p-0">
                  {(item: Suggestion) => (
                    <Autocomplete.Item
                      key={item.value}
                      value={item}
                      className="flex min-h-10 cursor-default flex-wrap items-center gap-x-3 gap-y-0.5 px-2.5 py-2 text-sm outline-none select-none data-highlighted:bg-accent data-highlighted:text-accent-foreground pointer-coarse:min-h-11"
                    >
                      <span className="min-w-0 font-mono break-all" translate="no">
                        {item.value}
                      </span>
                      {item.note !== undefined && (
                        <span className="text-xs text-muted-foreground">{item.note}</span>
                      )}
                      {item.warning !== undefined && (
                        <span className="ms-auto text-xs font-medium">{item.warning}</span>
                      )}
                    </Autocomplete.Item>
                  )}
                </Autocomplete.List>
              </Autocomplete.Popup>
            </Autocomplete.Positioner>
          </Autocomplete.Portal>
        )}
      </Autocomplete.Root>
    </div>
  );
}
