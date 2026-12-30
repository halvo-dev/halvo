// `/admin/logs` (SPEC-0010 AC-06, D12, D13, D34; P-BASE-06; T-B07; TASK-0289,
// page audit P-07): the panel's daily log files (newest first). The header
// row holds the day, its size, the download of the whole day, the upload to the
// paste service of the operator if there is one (D57) and the deletion of a past
// day (`admin.settings.manage`; today is refused by the panel). Below it the
// filters: the level as a segmented control with the count of each level
// among the loaded lines, a text filter over the loaded lines, and "only
// errors", which asks the panel for the errors of the whole day. The lines
// are a virtualized table (log-table.tsx), loaded page by page.

import { Trans, useLingui } from "@lingui/react/macro";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { DownloadIcon, FileTextIcon, SearchXIcon, Trash2Icon } from "lucide-react";
import { useDeferredValue, useId, useMemo, useRef, useState } from "react";
import { PageHeader } from "@/components/layout/page-header";
import { Button, buttonVariants } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Label } from "@/components/ui/label";
import { LoadMoreButton } from "@/components/ui/load-more";
import { SearchField } from "@/components/ui/search-field";
import { Skeleton } from "@/components/ui/skeleton";
import { QueryFrame, SudoConfirmDialog } from "@/features/account/account-ui";
import { FilterBar, FilterSelect, filterSearchClass } from "@/features/admin/admin-filters";
import { AdminQueryFrame, LoadingFrame, useNumber } from "@/features/admin/admin-ui";
import { PasteUpload } from "@/features/admin/paste-upload";
import {
  filterRecords,
  type LevelFilter,
  LOG_LEVELS,
  type LogDay,
  levelCounts,
  logDaysQueryOptions,
  logDownloadHref,
  logKeys,
  logLinesQueryOptions,
  MAX_LOADED_LINES,
  parseLine,
  todayUtc,
} from "@/features/admin-logs/log-model";
import { LogTable, useLevelLabel } from "@/features/admin-logs/log-table";
import { checkboxClass } from "@/features/eggs/form-fields";
import { useRemovalFocus } from "@/lib/action-focus";
import { api, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

/** A day as the user reads it; the value stays the UTC date of the file name. */
function useDayLabel() {
  const { i18n } = useLingui();
  return (date: string) => {
    const parsed = new Date(`${date}T00:00:00Z`);
    if (Number.isNaN(parsed.getTime())) return date;
    return new Intl.DateTimeFormat(i18n.locale, { dateStyle: "full", timeZone: "UTC" }).format(
      parsed,
    );
  };
}

/** The log page's search params: day, level, errors only, text (`?day=&level=&errors=&q=`). */
export interface LogSearch {
  day?: string | undefined;
  level?: Exclude<LevelFilter, "all"> | undefined;
  errors?: true | undefined;
  q?: string | undefined;
}

export function validateLogSearch(search: Record<string, unknown>): LogSearch {
  const out: LogSearch = {};
  if (typeof search.day === "string" && /^\d{4}-\d{2}-\d{2}$/.test(search.day)) {
    out.day = search.day;
  }
  const level = LOG_LEVELS.find((value) => value === search.level);
  if (level !== undefined) out.level = level;
  if (search.errors === true || search.errors === "true") out.errors = true;
  if (typeof search.q === "string" && search.q !== "") out.q = search.q;
  return out;
}

export function LogsPage() {
  const { t } = useLingui();
  const days = useQuery(logDaysQueryOptions);
  return (
    <>
      <PageHeader
        title={t`Panel logs`}
        description={
          <Trans>
            The panel's own log, one file per day (UTC); times are shown in your time zone. Secrets
            are removed before a line is written; lines may contain IP addresses of clients.
          </Trans>
        }
      />
      <div className="flex min-w-0 flex-col gap-4">
        <AdminQueryFrame
          query={days}
          loadingLabel={t`Loading the log days…`}
          errorTitle={t`The log days could not be loaded`}
          noAccess={<Trans>You do not have permission to read the panel logs.</Trans>}
          skeleton={<LogSkeleton toolbar />}
        >
          {(list) =>
            list.data.length === 0 ? (
              <EmptyState
                icon={<FileTextIcon />}
                title={t`No log files yet`}
                description={
                  <Trans>
                    The panel writes its log to its log directory (HALVO_LOG_DIR, by default
                    /var/log/halvo) and keeps it for the days set under Settings.
                  </Trans>
                }
                data-empty="logs"
              />
            ) : (
              <LogBrowser days={list.data} />
            )
          }
        </AdminQueryFrame>
      </div>
    </>
  );
}

/** The loading shape of the viewer: the toolbar and a framed table of bars. */
function LogSkeleton({ toolbar: toolbarProp }: { toolbar?: boolean }) {
  const toolbar = toolbarProp ?? false;
  return (
    <div aria-hidden="true" className="flex min-w-0 flex-col gap-4">
      {toolbar && (
        <div className="flex flex-wrap items-end gap-3">
          <Skeleton className="h-10 w-72 max-w-full" />
          <Skeleton className="h-10 w-40" />
        </div>
      )}
      <div className="flex min-w-0 flex-col overflow-hidden rounded-xl border bg-card">
        <div className="h-8 border-b border-border-strong bg-subtle" />
        {["a", "b", "c", "d", "e", "f"].map((row) => (
          <div key={row} className="flex h-9 items-center gap-4 border-b px-3 last:border-b-0">
            <Skeleton className="h-3 w-16 shrink-0" />
            <Skeleton className="h-4 w-12 shrink-0" />
            <Skeleton className="h-3 w-2/5" />
            <Skeleton className="ms-auto hidden h-3 w-1/5 sm:block" />
          </div>
        ))}
      </div>
    </div>
  );
}

// The look of `SegmentedControl`; the levels stay native radio buttons with a
// count, so the arrow keys move between them.
const segmentClass =
  "relative inline-flex min-h-8 cursor-pointer items-center gap-1.5 rounded-md border border-transparent px-2.5 py-1 text-sm font-medium whitespace-nowrap text-muted-foreground transition-colors hover:text-foreground has-checked:border-border-strong has-checked:bg-secondary has-checked:text-foreground has-focus-visible:outline-2 has-focus-visible:outline-offset-1 has-focus-visible:outline-ring has-focus-visible:outline-solid pointer-coarse:min-h-11 motion-reduce:transition-none forced-colors:has-checked:border-[Highlight]";

function LogBrowser({ days }: { days: LogDay[] }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const n = useNumber();
  const dayLabel = useDayLabel();
  const levelLabel = useLevelLabel();
  const queryClient = useQueryClient();
  // TASK-0314: the day and the filters live in the URL like every list filter.
  const search: LogSearch = useSearch({ strict: false });
  const navigate = useNavigate();
  const setLogSearch = (patch: LogSearch) =>
    void navigate({
      to: ".",
      search: (previous: Record<string, unknown>) => validateLogSearch({ ...previous, ...patch }),
      replace: true,
      resetScroll: false,
    });
  const chosen = search.day;
  const setChosen = (day: string | undefined) => setLogSearch({ day });
  const errorsOnly = search.errors === true;
  const segment: LevelFilter = search.level ?? "all";
  const setSegment = (level: LevelFilter) =>
    setLogSearch({ level: level === "all" ? undefined : level });
  const text = search.q ?? "";
  const setText = (q: string) => setLogSearch({ q: q === "" ? undefined : q });
  const query = useDeferredValue(text);
  const [removing, setRemoving] = useState(false);
  // SPEC-0010 D12, D53: deleting a day needs admin.settings.manage besides
  // admin.logs.read; the dialog closes if that grant goes away (S-01: the
  // panel still decides the DELETE).
  const canDelete = canPerform(useCurrentUser(), "admin.settings.manage");
  const [status, setStatus] = useState("");
  // Another day takes the place of the deleted one; today has no delete button.
  const dayRef = useRef<HTMLSelectElement>(null);
  const removal = useRemovalFocus(dayRef);
  const day = days.find((candidate) => candidate.date === chosen) ?? days[0];
  const date = day?.date ?? "";
  const lines = useInfiniteQuery({
    ...logLinesQueryOptions(date, errorsOnly ? "error" : "debug"),
    enabled: date !== "",
  });
  const pages = lines.data?.pages;
  const records = useMemo(() => {
    const loaded = pages?.flatMap((page) => page.lines) ?? [];
    return loaded.map((line, index) => parseLine(line, index));
  }, [pages]);
  const counts = useMemo(() => levelCounts(records), [records]);
  const shown = useMemo(() => filterRecords(records, segment, query), [records, segment, query]);
  const filtered = segment !== "all" || query.trim() !== "";
  const today = date === todayUtc();
  const segments: { value: LevelFilter; label: string }[] = [
    { value: "all", label: t`All` },
    ...LOG_LEVELS.map((level) => ({ value: level, label: levelLabel(level) })),
  ];

  // The upload takes what the panel filters: the whole day, or only its errors.
  const uploadLevel = errorsOnly ? "error" : "debug";
  const uploadOf = {
    params: { path: { date }, query: { level: uploadLevel } },
  } as const;

  if (day === undefined) return null;
  return (
    <>
      <FilterBar
        label={t`Filter the log lines`}
        status={
          records.length > 0 ? (
            <span className="tabular-nums" data-fact="line-count">
              {filtered
                ? t`${n(shown.length)} of ${n(records.length)} loaded lines match.`
                : lines.hasNextPage
                  ? t`${n(records.length)} lines loaded, more available.`
                  : records.length === 1
                    ? t`1 line.`
                    : t`${n(records.length)} lines.`}
            </span>
          ) : (
            ""
          )
        }
        onReset={
          // Without a match the empty state below offers it.
          filtered && shown.length > 0
            ? () => setLogSearch({ level: undefined, q: undefined })
            : undefined
        }
        aside={
          <>
            <p
              className="flex min-w-0 flex-wrap items-center gap-x-3 text-sm text-muted-foreground tabular-nums"
              data-fact="day"
            >
              <span>{formatBytes(day.size_bytes, i18n.locale)}</span>
              <span>{day.parts === 1 ? t`1 file` : t`${n(day.parts)} files`}</span>
              {today && <span>{t`still being written, cannot be deleted`}</span>}
            </p>
            <div className="flex flex-wrap gap-2">
              <a
                href={logDownloadHref(date)}
                download={`panel-${date}.jsonl`}
                className={buttonVariants({ variant: "outline" })}
              >
                <DownloadIcon aria-hidden="true" />
                <Trans>Download the day</Trans>
              </a>
              <PasteUpload
                key={`${date}-${uploadLevel}`}
                name={["log", date, uploadLevel]}
                title={
                  errorsOnly
                    ? t`Upload the errors of ${dayLabel(date)}?`
                    : t`Upload the log of ${dayLabel(date)}?`
                }
                note={
                  <Trans>
                    These are the last 1,000 lines at most. Passwords, tokens and keys are blacked
                    out. Email addresses, IP addresses and names in the lines stay readable: read
                    the text before you upload it.
                  </Trans>
                }
                load={() =>
                  unwrap(api.GET("/api/application/logs/{date}/upload-preview", uploadOf))
                }
                send={(body) =>
                  unwrap(api.POST("/api/application/logs/{date}/upload", { ...uploadOf, body }))
                }
              />
              {!today && canDelete && (
                <Button variant="destructive" onClick={() => setRemoving(true)}>
                  <Trash2Icon aria-hidden="true" />
                  <Trans>Delete the day</Trans>
                </Button>
              )}
            </div>
          </>
        }
      >
        <SearchField
          className={filterSearchClass}
          label={t`Search the loaded lines`}
          placeholder={t`Message, path, IP …`}
          value={text}
          onSearch={(q) => {
            setText(q);
            return true;
          }}
        />
        <FilterSelect
          ref={dayRef}
          label={t`Day`}
          className="flex-[1_1_100%] sm:w-60"
          value={date}
          onChange={(event) => {
            setChosen(event.currentTarget.value);
            setStatus("");
          }}
        >
          {days.map((candidate) => (
            <option key={candidate.date} value={candidate.date}>
              {dayLabel(candidate.date)}
            </option>
          ))}
        </FilterSelect>
        <div className="flex min-w-0 flex-col gap-1.5">
          <fieldset className="flex min-w-0 flex-col">
            <legend className="mb-1.5 text-sm leading-none font-medium">{t`Level`}</legend>
            <div className="flex w-fit max-w-full flex-wrap gap-[3px] rounded-lg border bg-background p-[3px]">
              {segments.map((option) => (
                <label key={option.value} className={segmentClass} data-segment={option.value}>
                  <input
                    type="radio"
                    name={`${id}-segment`}
                    value={option.value}
                    checked={segment === option.value}
                    onChange={() => setSegment(option.value)}
                    className="sr-only"
                  />
                  {option.label}{" "}
                  <span className="text-xs font-normal text-faint-foreground tabular-nums">
                    {n(counts[option.value])}
                  </span>
                </label>
              ))}
            </div>
          </fieldset>
          <div className="flex min-h-7 min-w-0 items-center gap-2 pointer-coarse:min-h-11">
            <input
              id={`${id}-errors`}
              type="checkbox"
              className={checkboxClass}
              checked={errorsOnly}
              aria-describedby={`${id}-errors-hint`}
              onChange={(event) =>
                setLogSearch({
                  errors: event.currentTarget.checked ? true : undefined,
                  level: undefined,
                })
              }
            />
            <Label htmlFor={`${id}-errors`} className="font-normal">
              {t`Only errors (whole day)`}
            </Label>
            <span id={`${id}-errors-hint`} className="sr-only">
              {t`Loads the errors of the whole day from the panel, not only of the loaded lines.`}
            </span>
          </div>
        </div>
      </FilterBar>
      <p role="status" className="text-sm break-words empty:sr-only">
        {status}
      </p>
      <section aria-label={t`Lines of ${dayLabel(date)}`} className="flex min-w-0 flex-col gap-3">
        {lines.isPending ? (
          <LoadingFrame label={t`Loading log lines…`}>
            <LogSkeleton />
          </LoadingFrame>
        ) : (
          <QueryFrame
            query={lines}
            loadingLabel={t`Loading log lines…`}
            errorTitle={t`The log lines could not be loaded`}
          >
            {() =>
              records.length === 0 ? (
                <EmptyState
                  icon={<FileTextIcon />}
                  title={errorsOnly ? t`No errors on this day` : t`No lines on this day`}
                  description={
                    errorsOnly
                      ? t`The panel logged no error on ${dayLabel(date)}.`
                      : t`The file of ${dayLabel(date)} holds no line yet.`
                  }
                  data-empty="lines"
                />
              ) : (
                <>
                  {shown.length === 0 ? (
                    <EmptyState
                      icon={<SearchXIcon />}
                      title={t`No loaded line matches`}
                      description={
                        lines.hasNextPage
                          ? t`The filters only search the loaded lines. Reset them, or load more lines.`
                          : t`Reset the filters to see every line of the day.`
                      }
                      action={
                        <Button
                          variant="outline"
                          onClick={() => {
                            setLogSearch({ level: undefined, q: undefined });
                          }}
                        >
                          <Trans>Reset filters</Trans>
                        </Button>
                      }
                      data-empty="filter"
                    />
                  ) : (
                    <LogTable records={shown} label={t`Log lines`} />
                  )}
                  {lines.hasNextPage && records.length >= MAX_LOADED_LINES && (
                    <p className="text-sm break-words" data-fact="line-cap">
                      {t`At most ${n(MAX_LOADED_LINES)} lines are shown here. Download the day to read the rest.`}
                    </p>
                  )}
                  {lines.hasNextPage && records.length < MAX_LOADED_LINES && (
                    <LoadMoreButton pending={lines.isFetchingNextPage} onLoad={lines.fetchNextPage}>
                      <Trans>Load more lines</Trans>
                    </LoadMoreButton>
                  )}
                  {lines.isFetchNextPageError && (
                    <p role="alert" className="text-sm break-words text-destructive">
                      {failureText(i18n, lines.error, t`More lines could not be loaded.`)}
                    </p>
                  )}
                </>
              )
            }
          </QueryFrame>
        )}
      </section>
      <SudoConfirmDialog
        open={removing && canDelete}
        onOpenChange={setRemoving}
        title={t`Delete the log of ${dayLabel(date)}?`}
        description={t`Every file of this day is deleted from the panel's log directory. Download it first if you still need it.`}
        confirmLabel={t`Delete the day`}
        pendingLabel={t`Deleting…`}
        finalFocus={removal.finalFocus}
        onConfirm={async () => {
          await unwrap(api.DELETE("/api/application/logs/{date}", { params: { path: { date } } }));
          removal.removed();
          setChosen(undefined);
          setStatus(t`The log of ${dayLabel(date)} was deleted.`);
          queryClient.removeQueries({ queryKey: [...logKeys.all, "lines", date] });
          await queryClient.invalidateQueries({ queryKey: logKeys.days() });
        }}
      />
    </>
  );
}
