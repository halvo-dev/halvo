// The panel log as a virtualized table (SPEC-0010 D12, D34; T-B07; TASK-0289,
// page audit P-07): one row per loaded line with its time (account time
// zone), level, message, request, status and duration; a row never scrolls
// sideways, long text ends in an ellipsis and the row's details show it whole
// together with every other field of the record and, behind a disclosure, the
// line as the panel wrote it. Only the rows in view (plus a margin) are in the
// DOM; rows have one fixed height and at most one row is open, so the offset
// math stays exact. Every value is rendered as a text node (never HTML) with
// its bidi controls made visible. The header row sticks to the top of the
// scroll container. Below 720 px of width a row takes two lines (time, level,
// status and duration over the message) and the request moves into the
// details.
import { Trans, useLingui } from "@lingui/react/macro";
import { ChevronRightIcon } from "lucide-react";
import { Fragment, useEffect, useId, useMemo, useRef, useState } from "react";
import { CopyButton } from "@/components/ui/copy-button";
import { Disclosure } from "@/features/admin/admin-ui";
import {
  displayLine,
  extraJson,
  type LogLevel,
  type LogRecord,
  rowTop,
  statusTone,
  windowRange,
} from "@/features/admin-logs/log-model";
import { Pill, type Tone } from "@/features/resources/resource-ui";
import { formatDateTime } from "@/lib/format";
import { useDisplayTimeZone } from "@/lib/time-zone";
import { cn } from "@/lib/utils";

/** Row heights in CSS px; set on each row, so the offset math never drifts with the font size. */
export const ROW_HEIGHT_WIDE = 36;
export const ROW_HEIGHT_NARROW = 56;
/** The sticky header row (wide layout; the narrow layout keeps it for screen readers only). */
const HEADER_HEIGHT = 32;
/** From this width of the table on, a row is one line with every column. */
const WIDE_FROM = 720;
/** The viewport before it is measured (and in environments without layout). */
const FALLBACK_HEIGHT = 480;
const FALLBACK_WIDTH = 1024;

export const LEVEL_TONE: Record<LogLevel, Tone> = {
  debug: "neutral",
  info: "busy",
  warn: "warn",
  error: "bad",
};

export function useLevelLabel() {
  const { t } = useLingui();
  return (level: LogLevel) =>
    level === "debug"
      ? t`Debug`
      : level === "info"
        ? t`Info`
        : level === "warn"
          ? t`Warning`
          : t`Error`;
}

const wideGrid =
  "grid grid-cols-[5.5rem_6rem_minmax(0,3fr)_minmax(0,2fr)_3.5rem_4.75rem] items-center gap-x-3 px-4";
const narrowGrid =
  "grid grid-cols-[auto_minmax(0,1fr)_auto_auto] grid-rows-[auto_auto] items-center gap-x-2 gap-y-1 px-4 py-1.5";

export function LogTable({ records, label }: { records: readonly LogRecord[]; label: string }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const timeZone = useDisplayTimeZone();
  const levelLabel = useLevelLabel();
  const viewport = useRef<HTMLElement>(null);
  const details = useRef<HTMLTableRowElement>(null);
  const [scrollTop, setScrollTop] = useState(0);
  const [size, setSize] = useState({ width: FALLBACK_WIDTH, height: FALLBACK_HEIGHT });
  // The open row, by its index among the loaded lines (stable across filters).
  const [open, setOpen] = useState<number | undefined>(undefined);
  const [detailsHeight, setDetailsHeight] = useState(0);

  useEffect(() => {
    const element = viewport.current;
    if (element === null) return;
    const measure = () =>
      setSize({
        width: element.clientWidth || FALLBACK_WIDTH,
        height: element.clientHeight || FALLBACK_HEIGHT,
      });
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  const openPos = useMemo(() => {
    if (open === undefined) return undefined;
    const pos = records.findIndex((record) => record.index === open);
    return pos === -1 ? undefined : pos;
  }, [records, open]);

  // The open row's details are measured while they are in the DOM; the last
  // height stays valid while they are scrolled out of the window.
  useEffect(() => {
    const element = details.current;
    if (openPos === undefined) {
      setDetailsHeight(0);
      return;
    }
    if (element === null) return;
    const measure = () => setDetailsHeight(element.offsetHeight);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  });

  const wide = size.width >= WIDE_FROM;
  const rowHeight = wide ? ROW_HEIGHT_WIDE : ROW_HEIGHT_NARROW;
  const header = wide ? HEADER_HEIGHT : 0;
  const extra = openPos === undefined ? 0 : detailsHeight;
  const { start, end } = windowRange(
    scrollTop - header,
    size.height - header,
    rowHeight,
    records.length,
    openPos,
    extra,
  );
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const clock = new Intl.DateTimeFormat(i18n.locale, {
    timeStyle: "medium",
    ...(timeZone !== undefined ? { timeZone } : {}),
  });
  const timeOf = (iso: string) => clock.format(new Date(iso));
  const ms = (value: number) =>
    t`${new Intl.NumberFormat(i18n.locale, { maximumFractionDigits: value < 10 ? 1 : 0 }).format(value)} ms`;
  const rowCount = records.length + 1 + (openPos === undefined ? 0 : 1);
  const rowIndex = (pos: number) => pos + 2 + (openPos !== undefined && pos > openPos ? 1 : 0);
  const grid = wide ? wideGrid : narrowGrid;
  const headCell = "truncate text-xs font-medium text-muted-foreground";

  return (
    <section
      ref={viewport}
      aria-label={label}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable region must be reachable by keyboard (WCAG 2.1.1, axe scrollable-region-focusable).
      tabIndex={0}
      className={cn(
        "h-[max(22rem,min(44rem,calc(100svh-20rem)))] min-w-0 overflow-x-hidden overflow-y-auto rounded-xl border bg-card text-sm outline-none contain-strict focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring",
        // A row reached with Tab never hides under the sticky header.
        wide && "scroll-pt-8",
      )}
      onScroll={(event) => setScrollTop(event.currentTarget.scrollTop)}
      data-log-viewport=""
      data-layout={wide ? "wide" : "narrow"}
    >
      {/* Table elements laid out as blocks and grid rows (MWG responsive-table), so a
          window of rows can be rendered; the elements keep the table semantics. */}
      <table aria-label={label} aria-rowcount={rowCount} className="block min-w-0">
        <thead
          className={cn(
            "block",
            wide ? "sticky top-0 z-10 border-b border-border-strong bg-subtle" : "sr-only",
          )}
        >
          <tr aria-rowindex={1} className={wideGrid} style={{ height: HEADER_HEIGHT }}>
            <th scope="col" className={cn(headCell, "text-start")}>
              {t`Time`}
            </th>
            <th scope="col" className={cn(headCell, "text-start")}>
              {t`Level`}
            </th>
            <th scope="col" className={cn(headCell, "text-start")}>
              {t`Message`}
            </th>
            <th scope="col" className={cn(headCell, "text-start")}>
              {t`Request`}
            </th>
            <th scope="col" className={cn(headCell, "text-end")}>
              {t`Status`}
            </th>
            <th scope="col" className={cn(headCell, "text-end")}>
              {t`Duration`}
            </th>
          </tr>
        </thead>
        <tbody
          className="block"
          // The rows above the window are its top padding; the height holds every row.
          style={{
            height: records.length * rowHeight + extra,
            paddingTop: rowTop(start, rowHeight, openPos, extra),
          }}
        >
          {records.slice(start, end).map((record, offset) => {
            const pos = start + offset;
            const isOpen = pos === openPos;
            const detailsId = `${id}-details-${record.index}`;
            const message = displayLine(record.message);
            const request = [record.method, record.path].filter(Boolean).join(" ");
            return (
              <Fragment key={record.index}>
                <tr
                  aria-rowindex={rowIndex(pos)}
                  className={cn(
                    grid,
                    "border-b border-border",
                    record.level === "error" && "bg-danger-soft",
                    isOpen && "bg-muted",
                  )}
                  style={{ height: rowHeight }}
                  data-line={record.index}
                  data-level={record.level}
                >
                  <td className="truncate font-mono text-xs text-muted-foreground tabular-nums">
                    {record.time !== undefined ? (
                      <time dateTime={record.time}>{timeOf(record.time)}</time>
                    ) : (
                      <span aria-hidden="true">–</span>
                    )}
                  </td>
                  <td className="flex min-w-0 justify-start">
                    {/* Only a warning or an error is worth a colour; the pill's text and the
                        plain word start at the same x. */}
                    {record.level === "warn" || record.level === "error" ? (
                      <Pill tone={LEVEL_TONE[record.level]} className="py-0 whitespace-nowrap">
                        {levelLabel(record.level)}
                      </Pill>
                    ) : (
                      record.level !== undefined && (
                        <span className="px-2 text-xs text-muted-foreground">
                          {levelLabel(record.level)}
                        </span>
                      )
                    )}
                  </td>
                  <td className={cn("min-w-0", !wide && "col-span-full row-start-2")}>
                    <button
                      type="button"
                      aria-expanded={isOpen}
                      aria-controls={isOpen ? detailsId : undefined}
                      className="-mx-1 flex w-full min-w-0 items-center gap-1 rounded-sm px-1 py-0.5 text-start outline-none hover:bg-accent focus-visible:outline-2 focus-visible:outline-solid focus-visible:-outline-offset-2 focus-visible:outline-ring"
                      onClick={() => setOpen(isOpen ? undefined : record.index)}
                      data-row-toggle=""
                    >
                      <ChevronRightIcon
                        aria-hidden="true"
                        className={cn(
                          "size-3.5 shrink-0 text-muted-foreground transition-transform motion-reduce:transition-none",
                          isOpen && "rotate-90",
                        )}
                      />
                      <span
                        // The daemon and the panel log in English, also in Arabic.
                        dir="auto"
                        className={cn(
                          "min-w-0 truncate",
                          !record.parsed && "font-mono text-xs",
                          record.level === "error" && "font-medium",
                        )}
                      >
                        {message === "" ? (
                          <i className="text-muted-foreground">{t`(no message)`}</i>
                        ) : (
                          message
                        )}
                      </span>
                    </button>
                  </td>
                  <td
                    className={cn(
                      "min-w-0 truncate font-mono text-xs text-muted-foreground",
                      !wide && "hidden",
                    )}
                    translate="no"
                  >
                    {request !== "" && displayLine(request)}
                  </td>
                  <td
                    className={cn(
                      "text-end rtl:text-start font-mono text-xs tabular-nums",
                      record.status !== undefined && statusTone(record.status) === "bad"
                        ? "font-semibold text-destructive"
                        : record.status !== undefined && statusTone(record.status) === "warn"
                          ? "font-semibold text-warning"
                          : "text-muted-foreground",
                    )}
                  >
                    {record.status !== undefined && String(record.status)}
                  </td>
                  <td className="text-end text-xs whitespace-nowrap text-muted-foreground tabular-nums">
                    {record.durationMs !== undefined && ms(record.durationMs)}
                  </td>
                </tr>
                {isOpen && (
                  <tr
                    aria-rowindex={pos + 3}
                    ref={details}
                    className="block border-b border-border-strong bg-subtle"
                    data-details={record.index}
                  >
                    <td colSpan={6} id={detailsId} className="block">
                      <LineDetails
                        record={record}
                        levelLabel={levelLabel}
                        when={
                          record.time !== undefined
                            ? formatDateTime(record.time, i18n.locale, timeZone)
                            : undefined
                        }
                        duration={
                          record.durationMs !== undefined ? ms(record.durationMs) : undefined
                        }
                        position={t`Line ${n(record.index + 1)}`}
                      />
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </section>
  );
}

function LineDetails({
  record,
  levelLabel,
  when,
  duration,
  position,
}: {
  record: LogRecord;
  levelLabel: (level: LogLevel) => string;
  when: string | undefined;
  duration: string | undefined;
  position: string;
}) {
  const { t } = useLingui();
  const fields = extraJson(record);
  const scrollBlock =
    "min-w-0 overflow-auto rounded-md border bg-card p-2.5 font-mono text-xs break-all whitespace-pre-wrap outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";
  return (
    <div className="flex min-w-0 flex-col gap-3 px-4 py-3 sm:ps-9">
      {record.message !== "" && (
        <p
          // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable block must be reachable by keyboard (WCAG 2.1.1).
          tabIndex={0}
          className="max-h-32 min-w-0 overflow-auto rounded-sm text-sm break-words whitespace-pre-wrap outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring"
          data-whole-message=""
        >
          {displayLine(record.message)}
        </p>
      )}
      <dl className="grid min-w-0 grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1 text-xs sm:grid-cols-[max-content_minmax(0,1fr)_max-content_minmax(0,1fr)]">
        <dt className="text-muted-foreground">{t`Time`}</dt>
        <dd className="min-w-0 break-words tabular-nums">
          {when ?? <span className="text-muted-foreground">{t`No time in this line`}</span>}
        </dd>
        <dt className="text-muted-foreground">{t`Level`}</dt>
        <dd className="min-w-0">
          {record.level !== undefined ? (
            levelLabel(record.level)
          ) : (
            <span className="text-muted-foreground">{t`None`}</span>
          )}
        </dd>
        {(record.method !== undefined || record.path !== undefined) && (
          <>
            <dt className="text-muted-foreground">{t`Request`}</dt>
            <dd className="min-w-0 font-mono break-all" translate="no">
              {displayLine([record.method, record.path].filter(Boolean).join(" "))}
            </dd>
          </>
        )}
        {record.status !== undefined && (
          <>
            <dt className="text-muted-foreground">{t`Status`}</dt>
            <dd className="min-w-0 font-mono tabular-nums">{String(record.status)}</dd>
          </>
        )}
        {duration !== undefined && (
          <>
            <dt className="text-muted-foreground">{t`Duration`}</dt>
            <dd className="min-w-0 tabular-nums">{duration}</dd>
          </>
        )}
        <dt className="text-muted-foreground">{t`Position`}</dt>
        <dd className="min-w-0 tabular-nums">{position}</dd>
      </dl>
      {fields !== "" && (
        <div className="flex min-w-0 flex-col gap-1.5">
          <p className="text-xs font-medium text-muted-foreground">{t`Other fields`}</p>
          <pre
            // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable block must be reachable by keyboard (WCAG 2.1.1).
            tabIndex={0}
            translate="no"
            className={cn(scrollBlock, "max-h-48")}
            data-fields=""
          >
            {fields}
          </pre>
        </div>
      )}
      <Disclosure
        data-raw=""
        label={
          <span className="text-xs">
            <Trans>The line as the panel wrote it</Trans>
          </span>
        }
      >
        <div className="mt-2 flex min-w-0 flex-col items-start gap-2">
          <pre
            // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable block must be reachable by keyboard (WCAG 2.1.1).
            tabIndex={0}
            translate="no"
            className={cn(scrollBlock, "max-h-48 w-full")}
            data-whole-line=""
          >
            {displayLine(record.raw)}
          </pre>
          <div className="flex flex-wrap items-center gap-3">
            <CopyButton value={record.raw}>
              <Trans>Copy the line</Trans>
            </CopyButton>
          </div>
        </div>
      </Disclosure>
    </div>
  );
}
