// The event picker of the webhook form (D21, AC-14): the subscribable catalog
// events of the scope, grouped by area, with a text filter and "select shown" /
// "clear shown" per group. Labels come from the generated catalog. The event
// name is what the receiver gets; TASK-0298 (AC-02) moves it out of the
// option labels into a tooltip and the "Technical names" disclosure below,
// which lists the names of the selected events. The filter matches both.
// TASK-0312 (density rule 5): with more than one group (global webhooks,
// ~185 events) each group is a native disclosure whose summary says "x of y
// selected"; groups with selected events start open, typing a filter opens
// the groups it matches. A single group (server webhooks) stays a plain list.

import { Trans, useLingui } from "@lingui/react/macro";
import { ChevronRightIcon } from "lucide-react";
import { useId, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { activityLabel } from "@/features/activity/activity-model";
import { Disclosure } from "@/features/admin/admin-ui";
import { checkboxClass } from "@/features/eggs/form-fields";
import {
  subscribableEvents,
  WEBHOOK_LIMITS,
  type WebhookScope,
} from "@/features/webhooks/webhook-model";
import { keepEnterFromSubmitting } from "@/lib/keyboard";

type Group = "server" | "account" | "admin";

function groupOf(name: string): Group {
  if (name.startsWith("server:")) return "server";
  if (name.startsWith("admin:")) return "admin";
  return "account";
}

export function EventPicker({
  scope,
  selected,
  onChange,
  error,
  errorId,
  legendId,
}: {
  scope: WebhookScope;
  selected: readonly string[];
  onChange: (events: string[]) => void;
  error: string | undefined;
  errorId: string;
  legendId: string;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const [filter, setFilter] = useState("");
  const all = subscribableEvents(scope);
  const [openGroups, setOpenGroups] = useState<ReadonlySet<Group>>(
    () => new Set(selected.map(groupOf)),
  );
  const needle = filter.trim().toLowerCase();
  const matches = (name: string) =>
    needle === "" ||
    name.toLowerCase().includes(needle) ||
    activityLabel(name, i18n.locale).toLowerCase().includes(needle);
  const groupLabels: Record<Group, string> = {
    server: t`Server events`,
    account: t`Accounts and sign-ins`,
    admin: t`Admin actions`,
  };
  const groups = (["server", "account", "admin"] as const)
    .map((group) => ({ group, names: all.filter((name) => groupOf(name) === group) }))
    .filter((entry) => entry.names.length > 0);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const count = selected.length;
  const total = all.length;
  const set = new Set(selected);
  // Selected names the scope no longer offers (a catalog change) stay visible and removable.
  const unknown = selected.filter((name) => !all.some((known) => known === name));
  const toggle = (name: string, on: boolean) =>
    onChange(on ? [...selected, name] : selected.filter((value) => value !== name));
  const shownCount = groups.reduce((sum, entry) => sum + entry.names.filter(matches).length, 0);

  return (
    <fieldset
      aria-labelledby={legendId}
      aria-describedby={error !== undefined ? errorId : undefined}
      className="@container flex min-w-0 flex-col gap-3"
    >
      <legend id={legendId} className="sr-only">
        {t`Events`}
      </legend>
      <p className="text-sm text-muted-foreground" data-fact="event-count" aria-live="polite">
        {t`${n(count)} of ${n(total)} events selected (at most ${n(WEBHOOK_LIMITS.events)}).`}
      </p>
      {error !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      <div className="flex max-w-md flex-col gap-1.5">
        <Label htmlFor={`${id}-filter`}>{t`Filter events`}</Label>
        <Input
          id={`${id}-filter`}
          type="search"
          className="h-10"
          autoComplete="off"
          value={filter}
          // Enter in a search field looks for something; it must not send the form around it.
          onKeyDown={keepEnterFromSubmitting}
          onChange={(event) => {
            const value = event.currentTarget.value;
            setFilter(value);
            const typed = value.trim().toLowerCase();
            if (typed === "") return;
            // Reveal every group the filter matches; closing one again is the user's choice.
            const hits = all.filter(
              (name) =>
                name.toLowerCase().includes(typed) ||
                activityLabel(name, i18n.locale).toLowerCase().includes(typed),
            );
            setOpenGroups((current) => new Set([...current, ...hits.map(groupOf)]));
          }}
        />
      </div>
      {shownCount === 0 && (
        <p className="text-sm text-muted-foreground">
          <Trans>No event matches the filter.</Trans>
        </p>
      )}
      {groups.map(({ group, names }) => {
        const shown = names.filter(matches);
        if (shown.length === 0) return null;
        const headingId = `${id}-${group}`;
        const allShownSelected = shown.every((name) => set.has(name));
        const noneShownSelected = !shown.some((name) => set.has(name));
        const selectedInGroup = names.filter((name) => set.has(name)).length;
        const actions = (
          <div className="flex flex-wrap gap-2">
            <Button
              type="button"
              variant="outline"
              className="aria-disabled:opacity-50"
              // aria-disabled, not disabled: a focused button must not drop the focus (WCAG 2.4.3).
              aria-disabled={allShownSelected}
              onClick={() => {
                if (allShownSelected) return;
                onChange([...selected, ...shown.filter((name) => !set.has(name))]);
              }}
            >
              {needle === "" ? t`Select all` : t`Select shown`}
              <span className="sr-only">{`: ${groupLabels[group]}`}</span>
            </Button>
            <Button
              type="button"
              variant="outline"
              className="aria-disabled:opacity-50"
              aria-disabled={noneShownSelected}
              onClick={() => {
                if (noneShownSelected) return;
                const hidden = new Set<string>(shown);
                onChange(selected.filter((name) => !hidden.has(name)));
              }}
            >
              {needle === "" ? t`Clear` : t`Clear shown`}
              <span className="sr-only">{`: ${groupLabels[group]}`}</span>
            </Button>
          </div>
        );
        const list = (
          <ul
            className={
              groups.length === 1
                ? "grid max-h-72 grid-cols-1 gap-1 overflow-y-auto overscroll-contain rounded-lg border p-2 @xl:grid-cols-2 @4xl:grid-cols-3"
                : "grid max-h-72 grid-cols-1 gap-1 overflow-y-auto overscroll-contain @xl:grid-cols-2 @4xl:grid-cols-3"
            }
          >
            {shown.map((name) => {
              const checkboxId = `${id}-${name}`;
              return (
                <li key={name} className="flex min-w-0 items-start gap-2 rounded-md p-1.5">
                  <input
                    id={checkboxId}
                    type="checkbox"
                    // The box is 16 px, the label's line 20 px.
                    className={`${checkboxClass} mt-0.5`}
                    checked={set.has(name)}
                    onChange={(event) => toggle(name, event.currentTarget.checked)}
                    data-event={name}
                  />
                  <Label
                    htmlFor={checkboxId}
                    title={name}
                    className="min-w-0 leading-5 break-words"
                  >
                    {activityLabel(name, i18n.locale)}
                  </Label>
                </li>
              );
            })}
          </ul>
        );
        if (groups.length === 1) {
          return (
            <section
              key={group}
              aria-labelledby={headingId}
              className="flex min-w-0 flex-col gap-2"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 id={headingId} className="text-sm font-medium">
                  {groupLabels[group]}
                </h3>
                {actions}
              </div>
              {list}
            </section>
          );
        }
        return (
          <details
            key={group}
            open={openGroups.has(group)}
            onToggle={(event) => {
              const open = event.currentTarget.open;
              setOpenGroups((current) => {
                if (current.has(group) === open) return current;
                const next = new Set(current);
                if (open) next.add(group);
                else next.delete(group);
                return next;
              });
            }}
            className="group/events min-w-0 rounded-lg border"
            data-event-group={group}
          >
            <summary className="flex min-h-11 cursor-pointer list-none flex-wrap items-center gap-x-2 gap-y-0.5 rounded-lg px-3 py-2 hover:bg-muted/60 focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
              <ChevronRightIcon
                aria-hidden="true"
                className="size-4 shrink-0 text-muted-foreground transition-transform group-open/events:rotate-90 motion-reduce:transition-none"
              />
              <span id={headingId} className="text-sm font-medium">
                {groupLabels[group]}
              </span>
              <span className="text-sm text-muted-foreground tabular-nums" data-group-count="">
                {t`${n(selectedInGroup)} of ${n(names.length)} selected`}
              </span>
            </summary>
            <div className="flex min-w-0 flex-col gap-2 border-t p-2">
              {actions}
              {list}
            </div>
          </details>
        );
      })}
      {count > 0 && (
        <Disclosure
          className="text-sm"
          data-technical-events=""
          label={t`Technical names of the selected events (${n(count)})`}
        >
          <p className="mt-2 text-muted-foreground">
            <Trans>A regular webhook sends these names in the event field of each delivery.</Trans>
          </p>
          <ul className="mt-2 flex flex-wrap gap-x-4 gap-y-1">
            {selected.map((name) => (
              <li key={name}>
                <code translate="no" className="font-mono text-xs break-all">
                  {name}
                </code>
              </li>
            ))}
          </ul>
        </Disclosure>
      )}
      {unknown.length > 0 && (
        <div className="flex flex-col gap-2 text-sm">
          <p>
            <Trans>Selected events this panel version does not offer for this webhook:</Trans>
          </p>
          <ul className="flex flex-wrap gap-2">
            {unknown.map((name) => (
              <li key={name}>
                <Button type="button" variant="outline" onClick={() => toggle(name, false)}>
                  <code translate="no" className="font-mono text-xs break-all">
                    {name}
                  </code>
                  <span className="sr-only">{t`Remove`}</span>
                </Button>
              </li>
            ))}
          </ul>
        </div>
      )}
    </fieldset>
  );
}
