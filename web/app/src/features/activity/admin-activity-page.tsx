// `/admin/activity` (SPEC-0008 D4, AC-14, P-UI-14): the audit log of the whole
// instance for holders of `admin.audit.read`, with the filters of
// `listAdminActivity` (event, scope, actor, subject, server, time range). The
// filters live in the URL, so a filtered log can be linked; text filters apply
// on submit, not per keystroke. IPs are shown when the panel sends them
// (`admin.activity.ips`, root admins).

import { Popover } from "@base-ui/react/popover";
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, SlidersHorizontalIcon, XIcon } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { selectClass } from "@/components/ui/control";
import { CountBadge } from "@/components/ui/count-badge";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { SearchField } from "@/components/ui/search-field";
import { ACTIVITY_PAGE_SIZE, ActivityFeed, eventOptions } from "@/features/activity/activity-feed";
import {
  activityLabel,
  catalogEventNames,
  subjectTypeLabel,
} from "@/features/activity/activity-model";
import {
  ACTIVITY_SCOPES,
  ACTIVITY_SUBJECT_TYPES,
  type AdminActivityFilters,
  contractTime,
  isGlobalId,
  parseAdminActivitySearch,
  SERVER_ID,
} from "@/features/activity/activity-search";
import { FilterBar, FilterSelect, filterSearchClass } from "@/features/admin/admin-filters";
import { api, unwrap } from "@/lib/api";
import { formatDateTime, fromZonedInputValue, toZonedInputValue } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const SCOPES = ACTIVITY_SCOPES;
const SUBJECT_TYPES = ACTIVITY_SUBJECT_TYPES;
/** The catalog events the contract's `ActivityName` admits (the test-only event is not one). */
const FILTER_EVENTS: ReadonlySet<string> = new Set(catalogEventNames(SCOPES));

export type { AdminActivityFilters };

/** Keeps only well-formed filters from the URL (it is user input) and only catalog events. */
export function validateAdminActivityFilters(
  search: Record<string, unknown>,
): AdminActivityFilters {
  const filters = parseAdminActivitySearch(search);
  if (filters.event !== undefined && !FILTER_EVENTS.has(filters.event)) delete filters.event;
  return filters;
}

export const adminActivityKeys = {
  list: (filters: AdminActivityFilters) => ["admin", "activity", filters] as const,
};

/** An ISO time as the value of a `datetime-local` input (the account's zone, minutes). */
function toLocalInput(iso: string | undefined): string {
  return toZonedInputValue(iso);
}

/** A `datetime-local` value as a contract time; "invalid" for a year outside 0000–9999. */
function fromLocalInput(value: string): string | "invalid" | undefined {
  if (value === "") return undefined;
  const ms = fromZonedInputValue(value);
  return ms === undefined ? "invalid" : (contractTime(ms) ?? "invalid");
}

export function AdminActivityPage({
  filters,
  onFilters,
}: {
  filters: AdminActivityFilters;
  onFilters: (filters: AdminActivityFilters) => void;
}) {
  const { t } = useLingui();
  const user = useCurrentUser();
  const allowed = canPerform(user, "admin.audit.read");
  return (
    <>
      <PageHeader
        title={t`Audit log`}
        description={
          <Trans>
            Every recorded action of the instance: admin changes, server activity and sign-ins.
          </Trans>
        }
      />
      {allowed ? (
        <div className="flex min-w-0 flex-col gap-5">
          <ActivityFilters filters={filters} onFilters={onFilters} />
          <AdminActivityResults filters={filters} onClear={() => onFilters({})} />
        </div>
      ) : (
        <Alert>
          <CircleAlertIcon aria-hidden="true" />
          <AlertDescription>
            <Trans>You do not have permission to read the audit log.</Trans>
          </AlertDescription>
        </Alert>
      )}
    </>
  );
}

/** Changed filters; `undefined` removes one. */
type FilterPatch = { [K in keyof AdminActivityFilters]?: AdminActivityFilters[K] | undefined };

const PRESETS = [
  { key: "24h", hours: 24 },
  { key: "7d", hours: 24 * 7 },
  { key: "30d", hours: 24 * 30 },
] as const;
type PresetKey = (typeof PRESETS)[number]["key"];

/** Which search parameter an ID from the search field fills: servers, actors, or any subject. */
export function searchTarget(value: string): "server_id" | "actor_id" | "subject_id" | undefined {
  if (SERVER_ID.test(value)) return "server_id";
  if (!isGlobalId(value)) return undefined;
  const prefix = value.slice(0, value.indexOf("_"));
  return ["usr", "key", "node"].includes(prefix) ? "actor_id" : "subject_id";
}

/** A button that opens a popover and stands in the bar like the selects beside it. */
const triggerClass = `${selectClass} flex items-center text-start data-[active=true]:border-primary`;
const popupClass =
  "flex w-[min(22rem,calc(100vw-2rem))] flex-col gap-4 rounded-xl border border-border-strong bg-popover p-4 text-sm text-popover-foreground shadow-md outline-none data-open:animate-in data-open:fade-in-0 data-closed:animate-out data-closed:fade-out-0 motion-reduce:animate-none";

function ActivityFilters({
  filters,
  onFilters,
}: {
  filters: AdminActivityFilters;
  onFilters: (filters: AdminActivityFilters) => void;
}) {
  const { t, i18n } = useLingui();
  const [queryError, setQueryError] = useState<string | undefined>(undefined);
  const scope = filters.scope;
  const events = eventOptions(
    catalogEventNames(scope !== undefined ? [scope] : SCOPES),
    (name) => activityLabel(name, i18n.locale),
    i18n.locale,
  );
  const scopeLabels: Record<(typeof SCOPES)[number], string> = {
    server: t`Server activity`,
    account: t`Accounts and sign-ins`,
    admin: t`Admin actions`,
  };
  const apply = (patch: FilterPatch) => {
    const next: Record<string, unknown> = { ...filters, ...patch };
    for (const key of Object.keys(next)) if (next[key] === undefined) delete next[key];
    const result = validateAdminActivityFilters(next);
    // An event of another area than the chosen one would match nothing.
    if (
      result.event !== undefined &&
      result.scope !== undefined &&
      !catalogEventNames([result.scope]).some((name) => name === result.event)
    ) {
      delete result.event;
    }
    onFilters(result);
  };

  function search(value: string): boolean {
    if (value === "") return true;
    const target = searchTarget(value);
    if (target === undefined) {
      setQueryError(
        t`Enter a full ID such as srv_01jd…, usr_01jd… or bkp_01jd… (26 characters after the prefix).`,
      );
      return false;
    }
    setQueryError(undefined);
    apply({ [target]: value });
    return true;
  }

  const active: { key: keyof AdminActivityFilters; label: string; value: string }[] = [];
  if (filters.server_id !== undefined)
    active.push({ key: "server_id", label: t`Server`, value: filters.server_id });
  if (filters.actor_id !== undefined)
    active.push({ key: "actor_id", label: t`Actor`, value: filters.actor_id });
  if (filters.subject_type !== undefined)
    active.push({
      key: "subject_type",
      label: t`Subject type`,
      value: subjectTypeLabel(i18n, filters.subject_type),
    });
  if (filters.subject_id !== undefined)
    active.push({ key: "subject_id", label: t`Subject`, value: filters.subject_id });
  const hasFilters = Object.keys(filters).length > 0;

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <FilterBar label={t`Filters`} onReset={hasFilters ? () => onFilters({}) : undefined}>
        <SearchField
          formLabel={t`Search the audit log`}
          label={t`Search by ID`}
          value=""
          mono
          clearOnSearch
          placeholder="srv_…, usr_…, bkp_…"
          error={queryError}
          onSearch={search}
          className={filterSearchClass}
        />
        <FilterSelect
          label={t`Area`}
          value={scope ?? ""}
          onChange={(change) =>
            apply({ scope: SCOPES.find((value) => value === change.currentTarget.value) })
          }
        >
          <option value="">{t`All`}</option>
          {SCOPES.map((value) => (
            <option key={value} value={value}>
              {scopeLabels[value]}
            </option>
          ))}
        </FilterSelect>
        <FilterSelect
          label={t`Event`}
          value={events.some((option) => option.value === filters.event) ? filters.event : ""}
          onChange={(change) =>
            apply({
              event: change.currentTarget.value === "" ? undefined : change.currentTarget.value,
            })
          }
        >
          <option value="">{t`All`}</option>
          {events.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </FilterSelect>
        <PeriodFilter key={`${filters.since}-${filters.until}`} filters={filters} apply={apply} />
        <AdvancedFilter key={JSON.stringify(filters)} filters={filters} apply={apply} />
      </FilterBar>
      {active.length > 0 && (
        <ul aria-label={t`Active ID filters`} className="flex min-w-0 flex-wrap gap-2">
          {active.map((item) => (
            <li
              key={item.key}
              className="inline-flex max-w-full min-w-0 items-center gap-1.5 rounded-md border bg-card py-1 pe-1 ps-2.5 text-xs"
            >
              <span className="text-muted-foreground">{item.label}</span>
              <code translate="no" className="min-w-0 font-mono break-all">
                {item.value}
              </code>
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label={t`Remove the filter ${item.label} ${item.value}`}
                onClick={() => apply({ [item.key]: undefined })}
              >
                <XIcon aria-hidden="true" />
              </Button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function PeriodFilter({
  filters,
  apply,
}: {
  filters: AdminActivityFilters;
  apply: (patch: FilterPatch) => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const [open, setOpen] = useState(false);
  const [since, setSince] = useState(() => toLocalInput(filters.since));
  const [until, setUntil] = useState(() => toLocalInput(filters.until));
  const [errors, setErrors] = useState<{ since?: string; until?: string }>({});
  const presetLabels: Record<PresetKey, string> = {
    "24h": t`Last 24 hours`,
    "7d": t`Last 7 days`,
    "30d": t`Last 30 days`,
  };
  const active = filters.since !== undefined || filters.until !== undefined;
  const summary = !active
    ? t`Any time`
    : filters.until === undefined && filters.since !== undefined
      ? t`since ${formatDateTime(filters.since, i18n.locale)}`
      : filters.since === undefined && filters.until !== undefined
        ? t`until ${formatDateTime(filters.until, i18n.locale)}`
        : t`custom`;

  function preset(hours: number) {
    apply({ since: contractTime(Date.now() - hours * 3_600_000), until: undefined });
    setOpen(false);
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    const from = fromLocalInput(since);
    const to = fromLocalInput(until);
    const next: { since?: string; until?: string } = {};
    const yearError = t`Enter a date with a year from 0000 to 9999.`;
    if (from === "invalid") next.since = yearError;
    if (to === "invalid") next.until = yearError;
    else if (from !== undefined && from !== "invalid" && to !== undefined && from > to) {
      next.until = t`The end must be after the start.`;
    }
    setErrors(next);
    if (next.since !== undefined || next.until !== undefined) {
      document.getElementById(`${id}-${next.since !== undefined ? "since" : "until"}`)?.focus();
      return;
    }
    apply({
      since: from === "invalid" ? undefined : from,
      until: to === "invalid" ? undefined : to,
    });
    setOpen(false);
  }

  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      <div className="flex min-w-0 flex-[1_1_calc(50%-0.75rem)] flex-col gap-1.5 sm:w-44 sm:flex-none">
        {/* The visible label; the button says it again for assistive technology. */}
        <span aria-hidden="true" className="text-sm leading-none font-medium">
          {t`Period`}
        </span>
        <Popover.Trigger className={triggerClass} data-active={active}>
          <span className="sr-only">{t`Period`} </span>
          <span className="min-w-0 truncate">{summary}</span>
        </Popover.Trigger>
      </div>
      <Popover.Portal>
        <Popover.Positioner className="isolate z-50 outline-none" align="start" sideOffset={6}>
          <Popover.Popup className={popupClass}>
            <Popover.Title className="text-sm font-semibold">{t`Period`}</Popover.Title>
            <div className="flex flex-wrap gap-2">
              {PRESETS.map((item) => (
                <Button
                  key={item.key}
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => preset(item.hours)}
                >
                  {presetLabels[item.key]}
                </Button>
              ))}
            </div>
            <form noValidate className="flex flex-col gap-3" onSubmit={submit}>
              <div className="flex min-w-0 flex-col gap-1.5">
                <Label htmlFor={`${id}-since`}>{t`From`}</Label>
                <Input
                  id={`${id}-since`}
                  type="datetime-local"
                  className="h-10"
                  value={since}
                  aria-invalid={errors.since !== undefined}
                  aria-describedby={errors.since !== undefined ? `${id}-since-error` : undefined}
                  onChange={(change) => setSince(change.currentTarget.value)}
                />
                {errors.since !== undefined && (
                  <p id={`${id}-since-error`} className="text-sm text-destructive">
                    {errors.since}
                  </p>
                )}
              </div>
              <div className="flex min-w-0 flex-col gap-1.5">
                <Label htmlFor={`${id}-until`}>{t`Until`}</Label>
                <Input
                  id={`${id}-until`}
                  type="datetime-local"
                  className="h-10"
                  value={until}
                  aria-invalid={errors.until !== undefined}
                  aria-describedby={errors.until !== undefined ? `${id}-until-error` : undefined}
                  onChange={(change) => setUntil(change.currentTarget.value)}
                />
                {errors.until !== undefined && (
                  <p id={`${id}-until-error`} className="text-sm text-destructive">
                    {errors.until}
                  </p>
                )}
              </div>
              <div className="flex flex-wrap gap-2">
                <Button type="submit">
                  <Trans>Apply period</Trans>
                </Button>
                {active && (
                  <Button
                    type="button"
                    variant="ghost"
                    onClick={() => {
                      apply({ since: undefined, until: undefined });
                      setOpen(false);
                    }}
                  >
                    <Trans>Any time</Trans>
                  </Button>
                )}
              </div>
            </form>
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  );
}

interface AdvancedDraft {
  actor_id: string;
  subject_type: string;
  subject_id: string;
  server_id: string;
}

function AdvancedFilter({
  filters,
  apply,
}: {
  filters: AdminActivityFilters;
  apply: (patch: FilterPatch) => void;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<AdvancedDraft>(() => ({
    actor_id: filters.actor_id ?? "",
    subject_type: filters.subject_type ?? "",
    subject_id: filters.subject_id ?? "",
    server_id: filters.server_id ?? "",
  }));
  const [errors, setErrors] = useState<Partial<Record<keyof AdvancedDraft, string>>>({});
  const set = (patch: Partial<AdvancedDraft>) => setDraft((current) => ({ ...current, ...patch }));
  const count = [
    filters.actor_id,
    filters.subject_type,
    filters.subject_id,
    filters.server_id,
  ].filter((value) => value !== undefined).length;

  function submit(event: FormEvent) {
    event.preventDefault();
    const next: Partial<Record<keyof AdvancedDraft, string>> = {};
    const idError = t`Enter a full ID such as usr_01jd… (26 characters after the prefix).`;
    if (draft.actor_id.trim() !== "" && !isGlobalId(draft.actor_id.trim())) next.actor_id = idError;
    if (draft.subject_id.trim() !== "" && !isGlobalId(draft.subject_id.trim())) {
      next.subject_id = idError;
    }
    if (draft.server_id.trim() !== "" && !SERVER_ID.test(draft.server_id.trim())) {
      next.server_id = t`Enter a full server ID such as srv_01jd… (26 characters after srv_).`;
    }
    setErrors(next);
    const firstInvalid = (Object.keys(next) as (keyof AdvancedDraft)[])[0];
    if (firstInvalid !== undefined) {
      document.getElementById(`${id}-${firstInvalid}`)?.focus();
      return;
    }
    const value = (text: string) => (text.trim() === "" ? undefined : text.trim());
    apply({
      actor_id: value(draft.actor_id),
      subject_type: SUBJECT_TYPES.find((type) => type === draft.subject_type),
      subject_id: value(draft.subject_id),
      server_id: value(draft.server_id),
    });
    setOpen(false);
  }

  const field = (key: keyof AdvancedDraft) => ({
    id: `${id}-${key}`,
    "aria-invalid": errors[key] !== undefined,
    "aria-describedby": errors[key] !== undefined ? `${id}-${key}-error` : undefined,
  });
  const fieldError = (key: keyof AdvancedDraft) =>
    errors[key] !== undefined && (
      <p id={`${id}-${key}-error`} className="text-sm break-words text-destructive">
        {errors[key]}
      </p>
    );
  const idInput = (key: "actor_id" | "subject_id" | "server_id", label: string, hint: string) => (
    <div className="flex min-w-0 flex-col gap-1.5">
      <Label htmlFor={`${id}-${key}`}>{label}</Label>
      <Input
        {...field(key)}
        className="h-10 font-mono"
        autoComplete="off"
        spellCheck={false}
        placeholder={hint}
        value={draft[key]}
        onChange={(change) => set({ [key]: change.currentTarget.value })}
      />
      {fieldError(key)}
    </div>
  );

  return (
    <Popover.Root open={open} onOpenChange={setOpen}>
      {/* On the line of the controls beside it: a label is 14 px high, 6 px above them. On a
          phone only the period stands beside it, or nothing. */}
      <Popover.Trigger
        render={<Button type="button" variant="outline" className="max-sm:self-end sm:mt-5" />}
        data-active={count > 0}
      >
        <SlidersHorizontalIcon aria-hidden="true" />
        {t`Advanced`}
        {count > 0 && <CountBadge>{count}</CountBadge>}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Positioner className="isolate z-50 outline-none" align="start" sideOffset={6}>
          <Popover.Popup className={popupClass}>
            <Popover.Title className="text-sm font-semibold">{t`Advanced filters`}</Popover.Title>
            <form noValidate className="flex flex-col gap-3" onSubmit={submit}>
              {idInput("actor_id", t`Actor ID`, "usr_…")}
              {idInput("server_id", t`Server ID`, "srv_…")}
              <div className="flex min-w-0 flex-col gap-1.5">
                <Label htmlFor={`${id}-subject_type`}>{t`Subject type`}</Label>
                <select
                  {...field("subject_type")}
                  className={selectClass}
                  value={draft.subject_type}
                  onChange={(change) => set({ subject_type: change.currentTarget.value })}
                >
                  <option value="">{t`Any subject`}</option>
                  {SUBJECT_TYPES.map((value) => (
                    <option key={value} value={value}>
                      {subjectTypeLabel(i18n, value)}
                    </option>
                  ))}
                </select>
              </div>
              {idInput("subject_id", t`Subject ID`, "bkp_…")}
              <div className="flex flex-wrap gap-2">
                <Button type="submit">
                  <Trans>Apply filters</Trans>
                </Button>
              </div>
            </form>
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  );
}

function AdminActivityResults({
  filters,
  onClear,
}: {
  filters: AdminActivityFilters;
  onClear: () => void;
}) {
  const { t } = useLingui();
  const filtered = Object.keys(filters).length > 0;
  return (
    <section aria-label={t`Audit log entries`} className="flex flex-col gap-3">
      <ActivityFeed
        queryKey={adminActivityKeys.list(filters)}
        fetchPage={(cursor) =>
          unwrap(
            api.GET("/api/application/activity", {
              params: {
                query: {
                  limit: ACTIVITY_PAGE_SIZE,
                  ...filters,
                  ...(cursor !== undefined ? { cursor } : {}),
                },
              },
            }),
          )
        }
        label={t`Audit log`}
        loadingText={t`Loading the audit log…`}
        errorTitle={t`The audit log could not be loaded`}
        filtered={filtered}
        empty={
          filtered ? (
            <Trans>No entries match these filters</Trans>
          ) : (
            <Trans>No activity recorded yet</Trans>
          )
        }
        emptyDescription={
          filtered ? (
            <Trans>Change or clear the filters to see more of the log.</Trans>
          ) : (
            <Trans>Admin changes, server activity and sign-ins appear here as they happen.</Trans>
          )
        }
        emptyAction={
          filtered ? (
            <Button variant="outline" onClick={onClear}>
              <Trans>Reset filters</Trans>
            </Button>
          ) : undefined
        }
      />
    </section>
  );
}
