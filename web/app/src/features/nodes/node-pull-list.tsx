// TASK-0692 (SPEC-0014 D78): the private addresses that downloads from a URL may
// reach, one line per entry. A refused entry shows the whole rule for its part,
// and focus follows the entry after one is added or removed.
import { Trans, useLingui } from "@lingui/react/macro";
import { PlusIcon, Trash2Icon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Mono } from "@/features/admin/admin-ui";
import {
  type EntryDraft,
  type EntryErrors,
  type EntryPart,
  PULL_ENTRIES_MAX,
  PULL_PORTS_MAX,
  withEntry,
} from "@/features/nodes/node-pull-model";

const rowClass =
  "grid min-w-0 grid-cols-[minmax(0,1fr)_auto] gap-x-2 gap-y-1.5 @md/settings:grid-cols-[minmax(0,1fr)_12rem_2.5rem]";
const hostClass = "col-span-full min-w-0 @md/settings:col-span-1";

export function PullEntryList({
  id,
  entries,
  errors,
  editable,
  labelledBy,
  describedBy,
  onChange,
}: {
  id: string;
  entries: readonly EntryDraft[];
  errors: EntryErrors;
  editable: boolean;
  labelledBy: string;
  describedBy: string;
  onChange: (entries: EntryDraft[]) => void;
}) {
  const { t } = useLingui();
  const listRef = useRef<HTMLFieldSetElement>(null);
  // The entry whose address gets the focus; none: the button that adds one.
  const [focus, setFocus] = useState<{ key: number | undefined } | null>(null);
  useEffect(() => {
    if (focus === null) return;
    const name = focus.key === undefined ? "[data-add-entry]" : `[data-entry-host="${focus.key}"]`;
    listRef.current?.querySelector<HTMLElement>(name)?.focus();
  }, [focus]);

  if (!editable) {
    return entries.length === 0 ? (
      <p className="text-sm text-muted-foreground" data-pull-entries="read-only">
        <Trans>The list is empty.</Trans>
      </p>
    ) : (
      <ul
        aria-labelledby={labelledBy}
        aria-describedby={describedBy}
        className="flex min-w-0 flex-col gap-1.5 text-sm"
        data-pull-entries="read-only"
      >
        {entries.map(({ key, host, ports }) => (
          <li key={key} className="flex min-w-0 flex-wrap gap-x-4">
            <Mono>{host}</Mono>
            <span className="text-muted-foreground">
              <Trans>Ports {ports}</Trans>
            </span>
          </li>
        ))}
      </ul>
    );
  }

  const ruleOf = (part: EntryPart): string =>
    part === "host"
      ? t`This address is not allowed. Enter a private address, a range or a DNS name. Private are 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10 and fc00::/7, without the metadata addresses of cloud providers. A range has at least /8 (IPv4) or /48 (IPv6) and starts with its first address. A DNS name has no wildcard, protocol or port.`
      : t`Enter 1 to ${PULL_PORTS_MAX} ports from 1 to 65535, separated by commas.`;

  function update(key: number, part: EntryPart, value: string) {
    onChange(entries.map((entry) => (entry.key === key ? { ...entry, [part]: value } : entry)));
  }

  function remove(index: number) {
    const next = entries.filter((_, i) => i !== index);
    setFocus({ key: (next[index] ?? next[index - 1])?.key });
    onChange(next);
  }

  function add() {
    const next = withEntry(entries);
    setFocus({ key: next.at(-1)?.key });
    onChange(next);
  }

  return (
    <fieldset
      ref={listRef}
      aria-labelledby={labelledBy}
      aria-describedby={describedBy}
      className="flex min-w-0 flex-col gap-3"
      data-pull-entries=""
    >
      {entries.length > 0 && (
        <>
          <div
            aria-hidden="true"
            className={`${rowClass} hidden text-sm font-medium @md/settings:grid`}
          >
            <span>
              <Trans>Address or name</Trans>
            </span>
            <span>
              <Trans>Ports</Trans>
            </span>
          </div>
          <ol className="flex min-w-0 flex-col gap-4 @md/settings:-mt-1.5 @md/settings:gap-2">
            {entries.map((entry, index) => {
              const number = index + 1;
              const base = `${id}-${entry.key}`;
              const refused = errors[entry.key] ?? [];
              const field = (part: EntryPart) => ({
                id: `${base}-${part}`,
                value: entry[part],
                onChange: (event: { currentTarget: HTMLInputElement }) =>
                  update(entry.key, part, event.currentTarget.value),
                autoComplete: "off",
                spellCheck: false,
                "aria-invalid": refused.includes(part),
                "aria-describedby": refused.includes(part) ? `${base}-${part}-error` : undefined,
              });
              return (
                <li key={entry.key} className={rowClass} data-pull-entry={number}>
                  <div className={`${hostClass} flex flex-col gap-1`}>
                    <Label htmlFor={`${base}-host`} className="@md/settings:sr-only">
                      <Trans>Address or name</Trans>
                    </Label>
                    <Input
                      {...field("host")}
                      aria-label={t`Address or name of entry ${number}`}
                      autoCapitalize="none"
                      translate="no"
                      maxLength={253}
                      className="h-10 font-mono"
                      data-entry-host={entry.key}
                    />
                  </div>
                  <div className="flex min-w-0 flex-col gap-1">
                    <Label htmlFor={`${base}-ports`} className="@md/settings:sr-only">
                      <Trans>Ports</Trans>
                    </Label>
                    <Input
                      {...field("ports")}
                      aria-label={t`Ports of entry ${number}`}
                      className="h-10 tabular-nums"
                    />
                  </div>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="size-10 self-end"
                    aria-label={t`Remove entry ${number}`}
                    onClick={() => remove(index)}
                  >
                    <Trash2Icon aria-hidden="true" />
                  </Button>
                  {refused.map((part) => (
                    <p
                      key={part}
                      id={`${base}-${part}-error`}
                      className="col-span-full text-sm break-words text-destructive"
                      data-entry-error={part}
                    >
                      {ruleOf(part)}
                    </p>
                  ))}
                </li>
              );
            })}
          </ol>
        </>
      )}
      <Button
        type="button"
        variant="outline"
        className="self-start"
        disabled={entries.length >= PULL_ENTRIES_MAX}
        onClick={add}
        data-add-entry=""
      >
        <PlusIcon aria-hidden="true" />
        <Trans>Add address</Trans>
      </Button>
    </fieldset>
  );
}
