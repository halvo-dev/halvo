// Shared pieces of the SPEC-0007 schedule views (TASK-0065): labels of task
// actions, run and step states, the schedule badges and a task summary. Names
// and commands are always rendered as text (T-B07).
import { Trans, useLingui } from "@lingui/react/macro";
import { Fragment } from "react";
import { Badge } from "@/components/ui/badge";
import { Pill, type Tone, toneToBadge } from "@/features/resources/resource-ui";
import {
  type DeletePathOutcome,
  deletePathOutcome,
  type PowerAction,
  type Schedule,
  type ScheduleRunState,
  type ScheduleRunStep,
  type ScheduleTask,
  type TaskAction,
} from "@/features/schedules/schedule-model";
import { visibleText } from "@/features/schedules/visible-text";

export function useTaskLabels() {
  const { t } = useLingui();
  return {
    action: (action: TaskAction): string => {
      switch (action) {
        case "power":
          return t`Power action`;
        case "command":
          return t`Console command`;
        case "backup":
          return t`Backup`;
        case "delete_files":
          return t`Delete files`;
      }
    },
    power: (power: PowerAction): string => {
      switch (power) {
        case "start":
          return t`Start`;
        case "stop":
          return t`Stop`;
        case "restart":
          return t`Restart`;
        case "kill":
          return t`Kill`;
      }
    },
  };
}

export function useRunStateLabel() {
  const { t } = useLingui();
  return (state: ScheduleRunState): { label: string; tone: Tone } => {
    switch (state) {
      case "queued":
        return { label: t`Queued`, tone: "busy" };
      case "waiting":
        return { label: t`Waiting`, tone: "busy" };
      case "running":
        return { label: t`Running`, tone: "busy" };
      case "succeeded":
        return { label: t`Succeeded`, tone: "good" };
      case "failed":
        return { label: t`Failed`, tone: "bad" };
      case "skipped_overlap":
        return { label: t`Skipped: the previous run was still running`, tone: "warn" };
      case "skipped_missed":
        return { label: t`Skipped: missed while the panel was offline`, tone: "warn" };
      case "skipped_offline":
        return { label: t`Skipped: the server was not running`, tone: "neutral" };
      case "skipped_deleted":
        // D66: the schedule or its server was deleted; no further task started.
        return { label: t`Ended: the schedule or its server was deleted`, tone: "neutral" };
    }
  };
}

export function useStepStateLabel() {
  const { t } = useLingui();
  return (state: ScheduleRunStep["state"]): { label: string; tone: Tone } => {
    switch (state) {
      case "pending":
        return { label: t`Not started`, tone: "neutral" };
      case "waiting":
        return { label: t`Waiting for its offset`, tone: "busy" };
      case "running":
        return { label: t`Running`, tone: "busy" };
      case "succeeded":
        return { label: t`Succeeded`, tone: "good" };
      case "failed":
        return { label: t`Failed`, tone: "bad" };
      case "uncertain":
        return { label: t`Outcome unknown (not repeated)`, tone: "warn" };
      case "timed_out":
        return { label: t`Timed out`, tone: "bad" };
      case "skipped":
        return { label: t`Skipped`, tone: "neutral" };
      case "skipped_deleted":
        return { label: t`Skipped: the server was deleted`, tone: "neutral" };
    }
  };
}

export function RunStatePill({ state }: { state: ScheduleRunState }) {
  const runLabel = useRunStateLabel();
  const { label, tone } = runLabel(state);
  return (
    <Badge dot tone={toneToBadge[tone]} data-run-state={state}>
      {label}
    </Badge>
  );
}

/** TASK-0268: whether a schedule runs, as a map symbol with its label. */
export function ScheduleStateLabel({ schedule }: { schedule: Schedule }) {
  const { t } = useLingui();
  if (schedule.active) {
    return (
      <Badge dot tone="success" data-badge="active">
        {t`Active`}
      </Badge>
    );
  }
  if (schedule.paused_reason === "schedule_authority_lost") {
    return (
      <Badge dot tone="danger" data-badge="authority-lost">
        {t`Paused: permission lost`}
      </Badge>
    );
  }
  return (
    <Badge dot tone="neutral" data-badge="paused">
      {t`Paused`}
    </Badge>
  );
}

export function ScheduleBadges({
  schedule,
  withState: withStateProp,
}: {
  schedule: Schedule;
  /** False when the row shows the state in its own column. */
  withState?: boolean;
}) {
  const withState = withStateProp ?? true;
  const { t } = useLingui();
  return (
    <span className="flex flex-wrap gap-1.5 empty:hidden">
      {withState && <ScheduleStateLabel schedule={schedule} />}
      {schedule.only_when_online && <Pill data-badge="only-online">{t`Only when online`}</Pill>}
    </span>
  );
}

/** One line per task: what it does, its wait and whether the run continues after a failure. */
export function TaskSummary({ tasks }: { tasks: readonly ScheduleTask[] }) {
  const { t } = useLingui();
  if (tasks.length === 0) {
    return <p className="text-sm text-muted-foreground">{t`No tasks: a run does nothing.`}</p>;
  }
  return (
    <ol className="flex list-decimal flex-col gap-1 pl-5 text-sm">
      {tasks
        .toSorted((a, b) => a.sequence - b.sequence)
        .map((task) => (
          <li key={task.id} className="min-w-0 break-words" data-task={task.action}>
            <TaskText
              action={task.action}
              payload={task.payload}
              offset={task.offset_seconds}
              continues={task.continue_on_failure}
            />
          </li>
        ))}
    </ol>
  );
}

/**
 * The text of one task; commands and paths are untrusted and stay visible
 * text. `complete` lists every path and every pattern of the ignore list on
 * its own line, for a schedule that somebody is about to accept.
 */
export function TaskText({
  action,
  payload,
  offset,
  continues,
  complete: completeProp,
}: {
  action: TaskAction;
  payload: ScheduleTask["payload"];
  offset: number;
  continues: boolean;
  complete?: boolean;
}) {
  const complete = completeProp ?? false;
  const { t, i18n } = useLingui();
  const labels = useTaskLabels();
  const wait = new Intl.NumberFormat(i18n.locale, {
    style: "unit",
    unit: "second",
    unitDisplay: "long",
  }).format(offset);
  const ignored = "backup" in payload ? (payload.backup.ignored ?? []).length : 0;
  return (
    <>
      <span className="font-medium">{labels.action(action)}</span>
      {": "}
      {"power" in payload && labels.power(payload.power)}
      {"command" in payload && <CodeText>{payload.command}</CodeText>}
      {"backup" in payload && (ignored > 0 ? t`with an ignore list (${ignored})` : t`all files`)}
      {"delete_files" in payload &&
        !complete &&
        payload.delete_files.map((path, index) => (
          <Fragment key={path}>
            {index > 0 && ", "}
            <CodeText>{path}</CodeText>
          </Fragment>
        ))}
      <span className="text-muted-foreground">
        {" "}
        {offset > 0 ? t`(after ${wait})` : t`(right away)`}
        {continues ? t`, continues on failure` : ""}
      </span>
      {complete && "delete_files" in payload && (
        <EntryList label={t`Paths of this task`} entries={payload.delete_files} />
      )}
      {complete && "backup" in payload && (
        <EntryList label={t`Ignore list of this task`} entries={payload.backup.ignored ?? []} />
      )}
    </>
  );
}

/** A command or path as typed; characters that would hide or reorder it are shown. */
export function CodeText({ children }: { children: string }) {
  return (
    <code translate="no" className="font-mono text-xs break-all whitespace-pre-wrap">
      {visibleText(children)}
    </code>
  );
}

/** Numbered like the problems of a file name them ("Path 2", "Line 3"). */
function EntryList({ label, entries }: { label: string; entries: readonly string[] }) {
  if (entries.length === 0) return null;
  // An entry can be in the list twice, so its place is part of the key.
  const lines = entries.map((text, index) => ({ key: `${index}:${text}`, text }));
  return (
    <ol
      aria-label={label}
      className="mt-1 flex list-decimal flex-col gap-0.5 pl-8 marker:text-muted-foreground"
    >
      {lines.map(({ key, text }) => (
        <li key={key} data-entry="">
          {text === "" ? (
            <span className="text-muted-foreground">
              <Trans>(empty line)</Trans>
            </span>
          ) : (
            <CodeText>{text}</CodeText>
          )}
        </li>
      ))}
    </ol>
  );
}

/** What a run did with each path of a delete-files task. */
export function DeletedPaths({
  paths,
  step,
}: {
  paths: readonly string[];
  step: Pick<ScheduleRunStep, "state" | "error_type">;
}) {
  const { t } = useLingui();
  const outcome = deletePathOutcome(step);
  const texts: Record<DeletePathOutcome, string> = {
    gone: t`Deleted or no longer there`,
    untouched: t`Not touched`,
    running: t`Being deleted…`,
    unknown: t`Unknown: it may still be there`,
  };
  return (
    <ul className="flex flex-col gap-1" aria-label={t`Paths of this task`} data-outcome={outcome}>
      {paths.map((path) => (
        <li key={path} className="flex min-w-0 flex-wrap items-baseline gap-x-2" data-path="">
          <CodeText>{path}</CodeText>
          <span className="text-muted-foreground">{texts[outcome]}</span>
        </li>
      ))}
    </ul>
  );
}
