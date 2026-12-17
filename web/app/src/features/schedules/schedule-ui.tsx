// Shared pieces of the SPEC-0007 schedule views (TASK-0065): labels of task
// actions, run and step states, the schedule badges and a task summary. Names
// and commands are always rendered as text (T-B07).
import { useLingui } from "@lingui/react/macro";
import { Badge } from "@/components/ui/badge";
import { Pill, type Tone, toneToBadge } from "@/features/resources/resource-ui";
import type {
  PowerAction,
  Schedule,
  ScheduleRunState,
  ScheduleRunStep,
  ScheduleTask,
  TaskAction,
} from "@/features/schedules/schedule-model";

export function useTaskLabels() {
  const { t, i18n } = useLingui();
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
          return i18n.locale === "de" ? "Dateilöschaufgabe" : "File deletion task";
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
  const { t, i18n } = useLingui();
  const labels = useTaskLabels();
  if (tasks.length === 0) {
    return <p className="text-sm text-muted-foreground">{t`No tasks: a run does nothing.`}</p>;
  }
  const seconds = (value: number) =>
    new Intl.NumberFormat(i18n.locale, {
      style: "unit",
      unit: "second",
      unitDisplay: "long",
    }).format(value);
  return (
    <ol className="flex list-decimal flex-col gap-1 pl-5 text-sm">
      {tasks
        .toSorted((a, b) => a.sequence - b.sequence)
        .map((task) => {
          const wait = seconds(task.offset_seconds);
          return (
            <li key={task.id} className="min-w-0 break-words" data-task={task.action}>
              <span className="font-medium">{labels.action(task.action)}</span>
              {task.action !== "delete_files" && ": "}
              {"power" in task.payload && labels.power(task.payload.power)}
              {"command" in task.payload && (
                <code translate="no" className="font-mono text-xs break-all">
                  {task.payload.command}
                </code>
              )}
              {"backup" in task.payload &&
                ((task.payload.backup.ignored ?? []).length > 0
                  ? t`with an ignore list (${(task.payload.backup.ignored ?? []).length})`
                  : t`all files`)}
              <span className="text-muted-foreground">
                {" "}
                {task.offset_seconds > 0 ? t`(after ${wait})` : t`(right away)`}
                {task.continue_on_failure ? t`, continues on failure` : ""}
              </span>
            </li>
          );
        })}
    </ol>
  );
}
