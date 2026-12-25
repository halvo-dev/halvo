// TASK-0286 (P-01): activity as a timeline. Events are grouped by day, each
// one line in plain language with a category glyph; runs of identical events
// collapse into one expandable row. Raw data (event key, IDs, IP, recorded
// values) is behind the row's disclosure: a sticky detail pane beside the
// timeline when there is room, a dialog sheet otherwise. Every recorded value
// is rendered as a React text node, never as markup (T-B07).

import { msg, plural } from "@lingui/core/macro";
import { Plural, Trans, useLingui } from "@lingui/react/macro";
import { ChevronDownIcon, ChevronRightIcon, XIcon } from "lucide-react";
import {
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/copy-button";
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/components/ui/dialog";
import { ActivityGlyph } from "@/features/activity/activity-glyph";
import {
  type AnyActivityEvent,
  activityLabel,
  actorLabel,
  OWNER_MARKER,
  ownerLabel,
  propertyEntries,
  propertyText,
  subjectTypeLabel,
} from "@/features/activity/activity-model";
import {
  activityDetail,
  activityNote,
  activitySentence,
} from "@/features/activity/activity-sentences";
import {
  ACTIVITY_CATEGORIES,
  type ActivityCategory,
  activityCategory,
  clockTime,
  dayLabel,
  groupTimeline,
  isFailureEvent,
  mainSubject,
  type TimelineRun,
} from "@/features/activity/activity-timeline-model";
import {
  formatDateTime,
  formatListTime,
  getDisplayTimeZone,
  getMinute,
  subscribeDisplayTimeZone,
  subscribeMinute,
} from "@/lib/format";
import { occurrenceKeys } from "@/lib/occurrence-keys";
import { cn } from "@/lib/utils";

/** The timeline width from which the detail pane sits beside it (56rem). */
const PANE_MIN_WIDTH = 896;

type I18nLike = ReturnType<typeof useLingui>["i18n"];
type Heading = "h2" | "h3";

/** Whether the timeline has room for the pane, from its own width (not the viewport). */
function useWideLayout(): [React.RefObject<HTMLDivElement | null>, boolean] {
  const ref = useRef<HTMLDivElement>(null);
  const [wide, setWide] = useState(true);
  useLayoutEffect(() => {
    const element = ref.current;
    if (element === null || typeof ResizeObserver === "undefined") return;
    const update = () => setWide(element.getBoundingClientRect().width >= PANE_MIN_WIDTH);
    update();
    const observer = new ResizeObserver(update);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return [ref, wide];
}

function useDisplayTimeZone(): string | undefined {
  return useSyncExternalStore(subscribeDisplayTimeZone, getDisplayTimeZone, getDisplayTimeZone);
}

// Sentinels for the React parts of a translated sentence.
const ACTOR = "⁣actor⁣";
const OBJECT = "⁣object⁣";

const FILE_EVENTS =
  /^server:(file\.(chmod|compress|create-directory|decompress|delete|download|rename|write)|sftp\.)/u;

function Name({ children }: { children: ReactNode }) {
  return (
    <strong className="font-semibold break-words hyphens-manual text-foreground">{children}</strong>
  );
}

/** The object of a sentence: "backup **Wochenend-Sicherung**", "**Lobby**", "**23 files**". */
function objectParts(i18n: I18nLike, event: AnyActivityEvent): { node: ReactNode; text: string } {
  const properties = event.properties as Record<string, unknown>;
  if (FILE_EVENTS.test(event.event)) {
    const count = typeof properties.file_count === "number" ? properties.file_count : undefined;
    const paths = Array.isArray(properties.paths) ? properties.paths : [];
    const first = typeof paths[0] === "string" ? paths[0] : undefined;
    const text =
      count === 1 && first !== undefined
        ? first
        : count !== undefined
          ? i18n._(msg`${plural(count, { one: "# file", other: "# files" })}`)
          : i18n._(msg`files`);
    return { node: <Name>{text}</Name>, text };
  }
  const subject = mainSubject(event);
  if (subject === undefined) {
    const text = i18n._(msg`an object`);
    return { node: text, text };
  }
  if (subject.type === "user" && subject.id === OWNER_MARKER) {
    const text = ownerLabel(i18n, subject.name);
    return { node: <Name>{text}</Name>, text };
  }
  if (subject.type === "server" || subject.type === "user") {
    const text = subject.name ?? subjectTypeLabel(i18n, subject.type);
    return { node: subject.name !== null ? <Name>{text}</Name> : text, text };
  }
  const type = subjectTypeLabel(i18n, subject.type);
  if (subject.name === null) return { node: type, text: type };
  return {
    node: (
      <>
        {type} <Name>{subject.name}</Name>
      </>
    ),
    text: `${type} ${subject.name}`,
  };
}

/** A quiet separator between the parts of a row. */
function Sep() {
  return (
    <>
      {" "}
      <span aria-hidden="true" className="px-0.5 text-faint-foreground">
        ·
      </span>{" "}
    </>
  );
}

function eventSentence(i18n: I18nLike, event: AnyActivityEvent): { node: ReactNode; text: string } {
  const properties = event.properties as Record<string, unknown>;
  const actor = actorLabel(i18n, event.actor, event.event);
  const object = objectParts(i18n, event);
  const detail = activityDetail(event.event, properties) ?? "";
  const descriptor = activitySentence(event.event, properties);
  const translated =
    descriptor !== undefined
      ? i18n._({ ...descriptor, values: { actor: ACTOR, object: OBJECT, detail } })
      : // An event this build has no sentence for: the actor and the catalog description.
        `${ACTOR}: ${activityLabel(event.event, i18n.locale)}`;
  const parts = translated.split(/(⁣(?:actor|object)⁣)/u).filter((part) => part !== "");
  const node = parts.map((part, index) => {
    // The parts never reorder between renders, so the index is a stable key.
    const key = `${index}-${part}`;
    if (part === ACTOR) return <Name key={key}>{actor}</Name>;
    if (part === OBJECT) return <span key={key}>{object.node}</span>;
    return <span key={key}>{part}</span>;
  });
  const text = translated.replaceAll(ACTOR, actor).replaceAll(OBJECT, object.text);
  return { node, text };
}

/**
 * The IP of a row: it moves to the next line in one piece and breaks only when
 * it is wider. On a phone it has its own line, without a dot in front.
 */
function RowIp({ ip }: { ip: string }) {
  return (
    <span className="text-muted-foreground max-sm:block">
      <span className="max-sm:hidden">
        <Sep />
      </span>
      <code
        translate="no"
        className="inline-block max-w-full align-baseline font-mono text-xs break-all"
      >
        {ip}
      </code>
    </span>
  );
}

/** Whether the row shows the IP: sign-in and account events, where it matters most. */
function showsIp(event: AnyActivityEvent): boolean {
  return (
    event.ip !== null && (event.event.startsWith("auth:") || event.event.startsWith("account:"))
  );
}

export function ActivityTimeline({
  events,
  label,
  focusEventId,
  headingLevel = 2,
  now: nowProp,
}: {
  events: AnyActivityEvent[];
  /** Accessible name of the timeline. */
  label: string;
  /** The event that takes focus (the first one of a page loaded with "Load older"). */
  focusEventId?: number | undefined;
  /** The level of the day headings: 3 inside a titled section. */
  headingLevel?: 2 | 3;
  /** Fixed "now" for tests; the live list follows a minute clock. */
  now?: number;
}) {
  const { t, i18n } = useLingui();
  const minute = useSyncExternalStore(subscribeMinute, getMinute, getMinute);
  const now = nowProp ?? minute;
  const timeZone = useDisplayTimeZone();
  const [layoutRef, wide] = useWideLayout();
  const [selectedId, setSelectedId] = useState<number | undefined>(undefined);
  const paneId = useId();
  const days = groupTimeline(events, timeZone);
  const selected = events.find((event) => event.id === selectedId);
  const DayHeading: Heading = headingLevel === 3 ? "h3" : "h2";

  const toggle = (id: number) => setSelectedId((current) => (current === id ? undefined : id));

  return (
    // The two columns follow the container in CSS (@4xl = 56rem, PANE_MIN_WIDTH):
    // `wide` only picks pane or dialog and lags a resize by a render, so a
    // column template set from it overflowed a just-narrowed page (320 px).
    <div ref={layoutRef} className="@container min-w-0">
      <div
        className={cn(
          "grid min-w-0 items-start gap-5",
          wide && "@4xl:grid-cols-[minmax(0,1fr)_minmax(18rem,22rem)]",
        )}
      >
        <ol aria-label={label} className="flex min-w-0 flex-col gap-6">
          {days.map((day) => {
            const headingId = `${paneId}-day-${day.key}`;
            return (
              <li
                key={day.key}
                // Long histories: days off screen skip layout and paint (rows stay in the tree).
                className="flex min-w-0 flex-col gap-2 [contain-intrinsic-size:auto_480px] [content-visibility:auto]"
              >
                <DayHeading
                  id={headingId}
                  className="flex items-baseline gap-2 px-1 text-sm font-semibold"
                >
                  <span>{dayLabel(i18n, day.key, now, timeZone)}</span>
                  <span className="text-xs font-normal text-faint-foreground tabular-nums">
                    <Plural value={day.count} one="# entry" other="# entries" />
                  </span>
                </DayHeading>
                <ol className="flex min-w-0 flex-col rounded-xl border bg-card">
                  {day.runs.map((run) => (
                    <li
                      key={run.events[0].id}
                      className="border-b last:border-b-0 has-[[aria-expanded=true]]:bg-accent/40"
                    >
                      {run.events.length === 1 ? (
                        <EventRow
                          event={run.events[0]}
                          now={now}
                          timeZone={timeZone}
                          selected={selectedId === run.events[0].id}
                          focused={focusEventId === run.events[0].id}
                          wide={wide}
                          paneId={paneId}
                          onSelect={toggle}
                        />
                      ) : (
                        <RunRow
                          run={run}
                          now={now}
                          timeZone={timeZone}
                          selectedId={selectedId}
                          focusEventId={focusEventId}
                          wide={wide}
                          paneId={paneId}
                          onSelect={toggle}
                        />
                      )}
                    </li>
                  ))}
                </ol>
              </li>
            );
          })}
        </ol>
        {wide ? (
          <section
            id={paneId}
            aria-label={t`Entry details`}
            className="sticky top-[calc(var(--shell-top)+1rem)] flex max-h-[calc(100svh-var(--shell-top)-2rem)] min-w-0 flex-col overflow-y-auto overscroll-contain rounded-xl border bg-panel"
            data-activity-pane=""
          >
            {selected !== undefined ? (
              <EventDetails
                event={selected}
                headingAs={DayHeading}
                timeZone={timeZone}
                now={now}
                onClose={() => setSelectedId(undefined)}
              />
            ) : (
              <LoadedOverview
                events={events}
                headingAs={DayHeading}
                timeZone={timeZone}
                now={now}
              />
            )}
          </section>
        ) : (
          <Dialog
            open={selected !== undefined}
            onOpenChange={(open) => {
              if (!open) setSelectedId(undefined);
            }}
          >
            <DialogContent size="md" className="p-0">
              {selected !== undefined && (
                <EventDetails
                  event={selected}
                  headingAs="h2"
                  timeZone={timeZone}
                  now={now}
                  inDialog
                />
              )}
            </DialogContent>
          </Dialog>
        )}
      </div>
    </div>
  );
}

function EventTime({
  iso,
  now,
  timeZone,
}: {
  iso: string;
  now: number;
  timeZone: string | undefined;
}) {
  const { i18n } = useLingui();
  return (
    <time
      dateTime={iso}
      title={formatDateTime(iso, i18n.locale, timeZone)}
      className="shrink-0 text-xs whitespace-nowrap text-muted-foreground tabular-nums"
    >
      {formatListTime(iso, i18n.locale, now, { timeZone, withinDay: true })}
    </time>
  );
}

function EventRow({
  event,
  now,
  timeZone,
  selected,
  focused,
  wide,
  paneId,
  onSelect,
  nested: nestedProp,
}: {
  event: AnyActivityEvent;
  now: number;
  timeZone: string | undefined;
  selected: boolean;
  focused: boolean;
  wide: boolean;
  paneId: string;
  onSelect: (id: number) => void;
  nested?: boolean;
}) {
  const nested = nestedProp ?? false;
  const { t, i18n } = useLingui();
  const sentence = eventSentence(i18n, event);
  const note = activityNote(i18n, event.event, event.properties as Record<string, unknown>);
  const buttonRef = useRef<HTMLButtonElement>(null);
  const sentenceId = useId();
  useEffect(() => {
    if (focused) buttonRef.current?.focus();
  }, [focused]);
  const failure = isFailureEvent(event);
  return (
    <article
      aria-labelledby={sentenceId}
      data-event={event.event}
      data-event-id={event.id}
      className={cn(
        "relative flex min-w-0 items-start gap-3 px-4 py-2.5 transition-colors xl:px-[23px] has-[>button:hover]:bg-accent/40 motion-reduce:transition-none",
        nested && "pl-11 xl:pl-[3.1875rem]",
        selected && "bg-accent/60",
      )}
    >
      <ActivityGlyph
        category={activityCategory(event.event)}
        failure={failure}
        className="mt-0.5"
      />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5 sm:flex-row sm:items-baseline sm:gap-3">
        <p id={sentenceId} className="min-w-0 flex-1 text-sm break-words text-foreground/90">
          {sentence.node}
          {note !== undefined && (
            <>
              <Sep />
              <span className="text-muted-foreground">{note}</span>
            </>
          )}
          {showsIp(event) && event.ip !== null && <RowIp ip={event.ip} />}
        </p>
        <EventTime iso={event.occurred_at} now={now} timeZone={timeZone} />
      </div>
      <button
        ref={buttonRef}
        type="button"
        aria-label={t`Details: ${sentence.text}`}
        aria-expanded={wide ? selected : undefined}
        aria-controls={wide ? paneId : undefined}
        aria-haspopup={wide ? undefined : "dialog"}
        onClick={() => onSelect(event.id)}
        className="shrink-0 rounded-md p-1 text-muted-foreground outline-none after:absolute after:inset-0 after:content-[''] hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
      >
        <ChevronRightIcon
          aria-hidden="true"
          className={cn(
            "size-4 transition-transform motion-reduce:transition-none",
            selected && wide && "rotate-90",
          )}
        />
      </button>
    </article>
  );
}

function RunRow({
  run,
  now,
  timeZone,
  selectedId,
  focusEventId,
  wide,
  paneId,
  onSelect,
}: {
  run: TimelineRun;
  now: number;
  timeZone: string | undefined;
  selectedId: number | undefined;
  focusEventId: number | undefined;
  wide: boolean;
  paneId: string;
  onSelect: (id: number) => void;
}) {
  const { i18n } = useLingui();
  const [open, setOpen] = useState(false);
  const toggleRef = useRef<HTMLButtonElement>(null);
  const listId = useId();
  const sentenceId = useId();
  const first = run.events[0];
  const last = run.events.at(-1) ?? first;
  const sentence = eventSentence(i18n, first);
  const contains = (id: number | undefined) => run.events.some((event) => event.id === id);
  const focusInside = contains(focusEventId);
  useEffect(() => {
    if (focusInside && !open) toggleRef.current?.focus();
  }, [focusInside, open]);
  const count = run.events.length;
  const from = clockTime(last.occurred_at, i18n.locale, timeZone);
  const until = clockTime(first.occurred_at, i18n.locale, timeZone);
  return (
    <article aria-labelledby={sentenceId} data-event={first.event} data-run={count}>
      <div className="relative flex min-w-0 items-start gap-3 px-4 py-2.5 transition-colors xl:px-[23px] has-[>button:hover]:bg-accent/40 motion-reduce:transition-none">
        <ActivityGlyph
          category={activityCategory(first.event)}
          failure={isFailureEvent(first)}
          className="mt-0.5"
        />
        <div className="flex min-w-0 flex-1 flex-col gap-0.5 sm:flex-row sm:items-baseline sm:gap-3">
          <p id={sentenceId} className="min-w-0 flex-1 text-sm break-words text-foreground/90">
            <span className="mr-1.5 inline-flex rounded-sm bg-secondary px-1.5 py-px text-xs font-semibold text-foreground tabular-nums">
              {count}×
            </span>
            {sentence.node}
            <Sep />
            <span className="text-muted-foreground">
              <Trans>
                between {from} and {until}
              </Trans>
            </span>
            {showsIp(first) && first.ip !== null && <RowIp ip={first.ip} />}
          </p>
          <EventTime iso={first.occurred_at} now={now} timeZone={timeZone} />
        </div>
        <button
          ref={toggleRef}
          type="button"
          aria-expanded={open}
          aria-controls={listId}
          onClick={() => setOpen((current) => !current)}
          className="shrink-0 rounded-md p-1 text-muted-foreground outline-none after:absolute after:inset-0 after:content-[''] hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
        >
          <span className="sr-only">
            {open ? (
              <Trans>
                Hide the {count} entries: {sentence.text}
              </Trans>
            ) : (
              <Trans>
                Show the {count} entries: {sentence.text}
              </Trans>
            )}
          </span>
          <ChevronDownIcon
            aria-hidden="true"
            className={cn(
              "size-4 transition-transform motion-reduce:transition-none",
              open && "rotate-180",
            )}
          />
        </button>
      </div>
      <ol id={listId} hidden={!open} className="border-t border-dashed">
        {open &&
          run.events.map((event) => (
            <li key={event.id} className="border-b border-dashed last:border-b-0">
              <EventRow
                event={event}
                now={now}
                timeZone={timeZone}
                selected={selectedId === event.id}
                focused={focusEventId === event.id}
                wide={wide}
                paneId={paneId}
                onSelect={onSelect}
                nested
              />
            </li>
          ))}
      </ol>
    </article>
  );
}

function DetailRow({ term, children }: { term: ReactNode; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <dt className="text-xs text-muted-foreground">{term}</dt>
      <dd className="min-w-0 text-sm break-words">{children}</dd>
    </div>
  );
}

function Mono({ children }: { children: ReactNode }) {
  return (
    <code translate="no" className="font-mono text-xs break-all select-all">
      {children}
    </code>
  );
}

function EventDetails({
  event,
  headingAs: Title,
  timeZone,
  now,
  onClose,
  inDialog: inDialogProp,
}: {
  event: AnyActivityEvent;
  headingAs: Heading;
  timeZone: string | undefined;
  now: number;
  onClose?: () => void;
  inDialog?: boolean;
}) {
  const inDialog = inDialogProp ?? false;
  const { t, i18n } = useLingui();
  const sentence = eventSentence(i18n, event);
  const properties = propertyEntries(event.properties);
  // The contract does not forbid listing a subject twice.
  const subjectKeys = occurrenceKeys(
    event.subjects.map((subject) => `${subject.type}:${subject.id ?? subject.name ?? ""}`),
  );
  // Within the last hour the details also say "vor 5 Min." next to the full stamp.
  const elapsed = now - new Date(event.occurred_at).getTime();
  const relative =
    elapsed > -60_000 && elapsed < 3_600_000
      ? formatListTime(event.occurred_at, i18n.locale, now, { timeZone, withinDay: true })
      : undefined;

  const heading = inDialog ? (
    <DialogTitle className="text-section">{t`Entry details`}</DialogTitle>
  ) : (
    <Title className="text-section">{t`Entry details`}</Title>
  );
  const summary = inDialog ? (
    <DialogDescription className="text-sm text-foreground/90">{sentence.node}</DialogDescription>
  ) : (
    <p className="text-sm break-words text-foreground/90">{sentence.node}</p>
  );

  return (
    <div className="flex min-w-0 flex-col gap-4 p-5 sm:px-[23px]" data-activity-details={event.id}>
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 items-start gap-2.5">
          <ActivityGlyph
            category={activityCategory(event.event)}
            failure={isFailureEvent(event)}
            className="mt-1"
          />
          <div className="flex min-w-0 flex-col gap-1">
            {heading}
            {summary}
          </div>
        </div>
        {inDialog ? (
          <DialogClose render={<Button variant="ghost" size="icon" aria-label={t`Close`} />}>
            <XIcon aria-hidden="true" />
          </DialogClose>
        ) : (
          onClose !== undefined && (
            <Button variant="ghost" size="icon" aria-label={t`Close the details`} onClick={onClose}>
              <XIcon aria-hidden="true" />
            </Button>
          )
        )}
      </div>
      <dl className="grid min-w-0 gap-3">
        <DetailRow term={t`When`}>
          <time dateTime={event.occurred_at} className="tabular-nums">
            {formatDateTime(event.occurred_at, i18n.locale, timeZone)}
          </time>
          {relative !== undefined && (
            <>
              <Sep />
              <span className="text-muted-foreground">{relative}</span>
            </>
          )}
        </DetailRow>
        <DetailRow term={t`By`}>
          {actorLabel(i18n, event.actor, event.event)}
          {event.reported_by_node && (
            <span className="text-muted-foreground">
              {" "}
              <Trans>(reported by the node)</Trans>
            </span>
          )}
        </DetailRow>
        {event.ip !== null && (
          <DetailRow term={t`IP address`}>
            <Mono>{event.ip}</Mono>
          </DetailRow>
        )}
        {event.subjects.length > 0 && (
          <DetailRow term={t`Concerns`}>
            <ul className="flex min-w-0 flex-col gap-1">
              {event.subjects.map((subject, index) => (
                <li
                  key={subjectKeys[index]}
                  className="flex min-w-0 flex-wrap items-baseline gap-x-1.5"
                >
                  <span className="text-muted-foreground">
                    {subjectTypeLabel(i18n, subject.type)}
                  </span>
                  {subject.type === "user" && subject.id === OWNER_MARKER ? (
                    <span className="break-words">{ownerLabel(i18n, subject.name)}</span>
                  ) : (
                    subject.name !== null && <span className="break-words">{subject.name}</span>
                  )}
                  {/* The server projection hides a user's identity as null (D4). */}
                  {subject.id !== null && subject.id !== OWNER_MARKER && <Mono>{subject.id}</Mono>}
                </li>
              ))}
            </ul>
          </DetailRow>
        )}
      </dl>
      <section
        aria-label={t`Raw data`}
        className="flex min-w-0 flex-col gap-3 rounded-lg border bg-subtle p-3"
      >
        <div className="flex items-center justify-between gap-2">
          <p className="text-xs font-semibold text-muted-foreground">
            <Trans>Raw data</Trans>
          </p>
          <CopyButton variant="ghost" value={JSON.stringify(event, null, 2)} />
        </div>
        <dl className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs">
          <dt className="text-muted-foreground">{t`Event`}</dt>
          <dd className="min-w-0">
            <Mono>{event.event}</Mono>
          </dd>
          <dt className="text-muted-foreground">{t`Entry`}</dt>
          <dd className="min-w-0">
            <Mono>{event.id}</Mono>
          </dd>
          {event.actor.id !== null && event.actor.id !== OWNER_MARKER && (
            <>
              <dt className="text-muted-foreground">{t`Actor`}</dt>
              <dd className="min-w-0">
                <Mono>{event.actor.id}</Mono>
              </dd>
            </>
          )}
          {event.batch_id !== null && (
            <>
              <dt className="text-muted-foreground">{t`Batch`}</dt>
              <dd className="min-w-0">
                <Mono>{event.batch_id}</Mono>
              </dd>
            </>
          )}
          {properties.map(([key, value]) => (
            <div key={key} className="contents">
              <dt className="font-mono break-all text-muted-foreground" translate="no">
                {key}
              </dt>
              <dd className="min-w-0">
                <span className="font-mono break-all whitespace-pre-wrap">
                  {propertyText(i18n, value)}
                </span>
              </dd>
            </div>
          ))}
        </dl>
      </section>
    </div>
  );
}

/**
 * The pane before an entry is chosen: what the loaded entries cover, by area.
 * It counts only the loaded entries (an aggregate over the whole range needs a
 * panel endpoint, post-v1) and says so.
 */
function LoadedOverview({
  events,
  headingAs: Title,
  timeZone,
  now,
}: {
  events: AnyActivityEvent[];
  headingAs: Heading;
  timeZone: string | undefined;
  now: number;
}) {
  const { t, i18n } = useLingui();
  const counts = new Map<ActivityCategory, number>();
  let failures = 0;
  for (const event of events) {
    const category = activityCategory(event.event);
    counts.set(category, (counts.get(category) ?? 0) + 1);
    if (isFailureEvent(event)) failures += 1;
  }
  const newest = events[0];
  const oldest = events.at(-1);
  const max = Math.max(1, ...counts.values());
  const labels: Record<ActivityCategory, string> = {
    power: t`Server operation`,
    files: t`Files`,
    backup: t`Backups`,
    access: t`Access and sign-ins`,
    settings: t`Settings and configuration`,
  };
  const total = events.length;
  return (
    <div className="flex min-w-0 flex-col gap-4 p-5 sm:px-[23px]" data-activity-overview="">
      <div className="flex flex-col gap-1">
        <Title className="text-section">{t`Overview`}</Title>
        {newest !== undefined && oldest !== undefined && (
          <p className="text-sm text-muted-foreground">
            <Plural value={total} one="# loaded entry" other="# loaded entries" />
            <Sep />
            <time
              dateTime={oldest.occurred_at}
              title={formatDateTime(oldest.occurred_at, i18n.locale, timeZone)}
            >
              {formatListTime(oldest.occurred_at, i18n.locale, now, { timeZone })}
            </time>
            {" – "}
            <time
              dateTime={newest.occurred_at}
              title={formatDateTime(newest.occurred_at, i18n.locale, timeZone)}
            >
              {formatListTime(newest.occurred_at, i18n.locale, now, { timeZone })}
            </time>
          </p>
        )}
      </div>
      <ul className="flex flex-col gap-2.5" aria-label={t`Entries by area`}>
        {ACTIVITY_CATEGORIES.filter((category) => (counts.get(category) ?? 0) > 0).map(
          (category) => {
            const count = counts.get(category) ?? 0;
            return (
              <li key={category} className="flex min-w-0 flex-col gap-1">
                <div className="flex items-center justify-between gap-2 text-sm">
                  <span className="flex min-w-0 items-center gap-2">
                    <ActivityGlyph category={category} />
                    <span className="break-words">{labels[category]}</span>
                  </span>
                  <span className="text-muted-foreground tabular-nums">{count}</span>
                </div>
                {/* An SVG bar: the CSP forbids inline styles, attributes carry the width. */}
                <svg
                  viewBox="0 0 100 4"
                  preserveAspectRatio="none"
                  aria-hidden="true"
                  focusable="false"
                  className="h-[5px] w-full overflow-hidden rounded-full"
                >
                  <rect width="100" height="4" className="fill-track" />
                  <rect
                    width={Math.max(2, (count / max) * 100)}
                    height="4"
                    className="fill-foreground/55"
                  />
                </svg>
              </li>
            );
          },
        )}
      </ul>
      {failures > 0 && (
        <p className="flex items-center gap-2 text-sm">
          <ActivityGlyph category="settings" failure />
          <Plural
            value={failures}
            one="# failure or warning among them"
            other="# failures or warnings among them"
          />
        </p>
      )}
      <p className="text-xs text-muted-foreground">
        <Trans>
          Counts only the loaded entries. Choose an entry to see who did what, from where, and the
          raw data.
        </Trans>
      </p>
    </div>
  );
}
