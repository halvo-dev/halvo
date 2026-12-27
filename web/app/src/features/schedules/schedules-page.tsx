// `/servers/$serverId/schedules` (SPEC-0007 AC-15, P-UI-08): the schedules of
// a server with cron, zone, next and last run, tasks, the paused-by-authority
// state with its reason (D9), run now (D7, D60), pause and resume, delete and
// the run history (D13, last 50), export and import as a file. Actions follow the caller's
// effective_permissions plus the action permission of every task (D60, D63);
// the panel decides every request (S-01).

import { Trans, useLingui } from "@lingui/react/macro";
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ChevronDownIcon,
  CircleAlertIcon,
  FileOutputIcon,
  PauseIcon,
  PencilIcon,
  PlayIcon,
  ShieldAlertIcon,
  Trash2Icon,
} from "lucide-react";
import { useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { LoadError } from "@/components/load-error";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button, buttonVariants } from "@/components/ui/button";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/ui/dropdown-menu";
import { EmptyState } from "@/components/ui/empty-state";
import { RowMenu } from "@/components/ui/row-menu";
import { Skeleton } from "@/components/ui/skeleton";
import {
  stackedTable,
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { toneToBadge } from "@/features/resources/resource-ui";
import { ScheduleDialog } from "@/features/schedules/schedule-dialog";
import { exportFileName } from "@/features/schedules/schedule-import";
import { ScheduleImportSheet } from "@/features/schedules/schedule-import-sheet";
import {
  deletedPathsOf,
  formatInZone,
  isRunActive,
  runHistoryInterval,
  SCHEDULES_MAX,
  type Schedule,
  type ScheduleRun,
  scheduleKeys,
  scheduleListInterval,
  tasksWithoutPermission,
} from "@/features/schedules/schedule-model";
import {
  DeletedPaths,
  RunStatePill,
  ScheduleBadges,
  ScheduleStateLabel,
  TaskSummary,
  useStepStateLabel,
} from "@/features/schedules/schedule-ui";
import { rowToggle } from "@/features/servers/row-toggle";
import { SectionHead } from "@/features/servers/section-head";
import { ServerFrame } from "@/features/servers/server-frame";
import { serverKeys } from "@/features/servers/server-queries";
import {
  type RemovalFocus,
  useFocusKeeper,
  useFocusTarget,
  useRemovalFocus,
  useRowRemovalFocus,
} from "@/lib/action-focus";
import { ApiError, api, problemCodeFromType, type Server, unwrap } from "@/lib/api";
import { saveTextFile } from "@/lib/download";
import { failureText } from "@/lib/form-errors";
import { formatDateTime } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";
import { cn } from "@/lib/utils";

// TASK-0268 (Nachtrelief): the schedules are one framed sheet on the panel
// surface. TASK-0311 (density rules 4 and 5): one table row per schedule —
// state, name, cron, next and last run, one primary action (Run now), the
// details toggle and the row menu; tasks, notices and the run history sit in
// the row's expansion. Below 48 rem the rows stack (MWG responsive-table).
const stack = stackedTable;

export function SchedulesPage({ serverId }: { serverId: string }) {
  return (
    <ServerFrame serverId={serverId}>{(server) => <ServerSchedules server={server} />}</ServerFrame>
  );
}

export function scheduleListQueryOptions(serverId: string, enabled: boolean) {
  return queryOptions({
    queryKey: scheduleKeys.server(serverId),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/schedules", {
          params: { path: { server_id: serverId } },
        }),
      ),
    enabled,
    retry: false,
    // F1: idle views refresh too, so due runs and authority loss show up.
    refetchInterval: (query) => scheduleListInterval(query.state.data?.data, Date.now()),
  });
}

function ServerSchedules({ server }: { server: Server }) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const canRead = canPerform(user, "server.schedules.read", server);
  const canCreate = canPerform(user, "server.schedules.create", server);
  const query = useQuery(scheduleListQueryOptions(server.id, canRead));
  const [status, setStatus] = useState("");
  const fullId = useId();
  const headingId = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const createRef = useRef<HTMLSpanElement>(null);
  // The 20th schedule disables both buttons, one of them with the focus.
  const keepFocus = useFocusKeeper(headingRef);
  const removal = useRemovalFocus(
    useFocusTarget(() => createRef.current?.querySelector("button") ?? null),
    headingRef,
  );

  async function refresh() {
    await queryClient.invalidateQueries({ queryKey: scheduleKeys.server(server.id) });
    await queryClient.invalidateQueries({ queryKey: serverKeys.detail(server.id) });
  }

  if (!canRead) {
    return (
      <Alert>
        <CircleAlertIcon aria-hidden="true" />
        <AlertDescription>
          <Trans>You do not have permission to see the schedules of this server.</Trans>
        </AlertDescription>
      </Alert>
    );
  }

  const schedules = query.data?.data ?? [];
  const full = schedules.length >= SCHEDULES_MAX;
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);

  return (
    <section aria-labelledby={headingId} className="flex flex-col gap-4">
      {/* TASK-0303 (density rule 2): the count sits on the heading's line.
          TASK-0306: the explanation sits behind an info button. */}
      <SectionHead
        id={headingId}
        headingRef={headingRef}
        title={t`Schedules`}
        count={
          query.isSuccess && (
            <p data-fact="schedule-limit" className="text-muted-foreground tabular-nums">
              {t`${n(schedules.length)} of ${n(SCHEDULES_MAX)} schedules`}
            </p>
          )
        }
        aboutLabel={t`About schedules`}
        about={
          <Trans>
            A schedule runs its tasks at the times of its cron expression: console commands, power
            actions, backups and deleting files.
          </Trans>
        }
        action={
          canCreate && (
            <>
              <span className="flex flex-wrap gap-2 sm:justify-end" {...keepFocus}>
                <ScheduleImportSheet
                  server={server}
                  disabled={full}
                  describedBy={full ? fullId : undefined}
                  fallbackFocus={headingRef}
                  onImported={async (saved) => {
                    setStatus(t`The schedule “${saved.name}” was imported.`);
                    await refresh();
                  }}
                />
                <span ref={createRef} className="contents">
                  <ScheduleDialog
                    server={server}
                    disabled={full}
                    describedBy={full ? fullId : undefined}
                    onSaved={async (saved) => {
                      setStatus(t`The schedule “${saved.name}” was created.`);
                      await refresh();
                    }}
                  />
                </span>
              </span>
              {full && (
                <p id={fullId} className="text-sm text-muted-foreground">
                  <Trans>The server has the maximum of 20 schedules. Delete one first.</Trans>
                </p>
              )}
            </>
          )
        }
      />
      <p role="status" className="text-sm empty:sr-only">
        {status}
      </p>
      {query.isPending ? (
        <div aria-busy="true" className="flex flex-col divide-y rounded-xl border bg-card">
          <p role="status" className="sr-only">
            {t`Loading the schedules…`}
          </p>
          {[0, 1, 2].map((row) => (
            <div key={row} className="flex items-center gap-6 px-3 py-2.5">
              <Skeleton className="h-5 w-16" />
              <Skeleton className="h-4 w-48 max-w-full" />
              <Skeleton className="hidden h-4 w-64 sm:block" />
            </div>
          ))}
        </div>
      ) : query.isError ? (
        <LoadError
          title={<Trans>The schedules could not be loaded</Trans>}
          error={query.error}
          onRetry={() => query.refetch()}
        />
      ) : schedules.length === 0 ? (
        <EmptyState
          data-empty="schedules"
          vignette="schedules"
          titleAs="h3"
          title={<Trans>No schedules yet</Trans>}
          description={
            canCreate ? (
              <Trans>Create a schedule to restart, back up or send commands automatically.</Trans>
            ) : (
              <Trans>There are no schedules on this server.</Trans>
            )
          }
        />
      ) : (
        <ScheduleTable
          server={server}
          schedules={schedules}
          removal={removal}
          onChanged={refresh}
          onStatus={setStatus}
        />
      )}
    </section>
  );
}

function ScheduleTable({
  server,
  schedules,
  removal,
  onChanged,
  onStatus,
}: {
  server: Server;
  schedules: readonly Schedule[];
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
  onStatus: (status: string) => void;
}) {
  const { t } = useLingui();
  const captionId = useId();
  return (
    <div className={stack.container}>
      <TableFrame aria-labelledby={captionId}>
        <Table className={stack.table}>
          <TableCaption id={captionId} className="sr-only">
            {t`Schedules of ${server.name}`}
          </TableCaption>
          <TableHeader sticky className={stack.head}>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{t`State`}</TableHead>
              <TableHead scope="col">{t`Name`}</TableHead>
              <TableHead scope="col">{t`Cron`}</TableHead>
              <TableHead scope="col">{t`Next run`}</TableHead>
              <TableHead scope="col">{t`Last run`}</TableHead>
              <TableHead scope="col">
                <span className="sr-only">{t`Actions`}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={stack.body}>
            {schedules.map((schedule) => (
              <ScheduleRow
                key={schedule.id}
                server={server}
                schedule={schedule}
                removal={removal}
                onChanged={onChanged}
                onStatus={onStatus}
              />
            ))}
          </TableBody>
        </Table>
      </TableFrame>
    </div>
  );
}

function ScheduleRow({
  server,
  schedule,
  removal,
  onChanged,
  onStatus,
}: {
  server: Server;
  schedule: Schedule;
  removal: RemovalFocus;
  onChanged: () => Promise<void>;
  onStatus: (status: string) => void;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const reasonId = useId();
  const detailsId = useId();
  const holds = (permission: Parameters<typeof canPerform>[1]) =>
    canPerform(user, permission, server);
  const canUpdate = holds("server.schedules.update");
  const canDelete = holds("server.schedules.delete");
  const missing = tasksWithoutPermission(schedule.tasks, holds);
  const blocked = missing.length > 0;
  const [pending, setPending] = useState<"run" | "toggle" | undefined>(undefined);
  const [error, setError] = useState<string | undefined>(undefined);
  const [expanded, setExpanded] = useState(false);
  const [dialog, setDialog] = useState<"edit" | "delete" | undefined>(undefined);
  const menuRef = useRef<HTMLButtonElement>(null);
  const afterRemoval = useRowRemovalFocus(removal, menuRef);
  const name = schedule.name;
  const authorityLost = !schedule.active && schedule.paused_reason === "schedule_authority_lost";
  const running = isRunActive(schedule.last_run_state);
  const short = (iso: string) => formatInZone(iso, schedule.timezone, i18n.locale, true);
  const showBlocked = blocked && (canUpdate || canDelete);
  const flagged = authorityLost || showBlocked;

  async function execute() {
    if (pending !== undefined || running) return;
    setPending("run");
    setError(undefined);
    try {
      await unwrap(
        api.POST("/api/client/servers/{server_id}/schedules/{schedule_id}/execute", {
          params: { path: { server_id: server.id, schedule_id: schedule.id } },
        }),
      );
      onStatus(t`A run of “${name}” was started.`);
      setExpanded(true);
      await onChanged();
    } catch (failure) {
      setError(
        failure instanceof ApiError && failure.code === "forbidden"
          ? t`You need the permission of every task in this schedule to run it.`
          : failureText(i18n, failure, t`The run could not be started. Try again.`),
      );
    } finally {
      setPending(undefined);
    }
  }

  async function toggle() {
    if (pending !== undefined) return;
    setPending("toggle");
    setError(undefined);
    try {
      await unwrap(
        api.PATCH("/api/client/servers/{server_id}/schedules/{schedule_id}", {
          params: { path: { server_id: server.id, schedule_id: schedule.id } },
          body: { active: !schedule.active },
        }),
      );
      onStatus(schedule.active ? t`“${name}” is paused.` : t`“${name}” is active again.`);
      await onChanged();
    } catch (failure) {
      setError(
        failure instanceof ApiError && failure.code === "forbidden"
          ? t`You need the permission of every task in this schedule to change it.`
          : failureText(i18n, failure, t`The change could not be saved. Try again.`),
      );
    } finally {
      setPending(undefined);
    }
  }

  async function remove(): Promise<string | undefined> {
    try {
      await unwrap(
        api.DELETE("/api/client/servers/{server_id}/schedules/{schedule_id}", {
          params: { path: { server_id: server.id, schedule_id: schedule.id } },
        }),
      );
      onStatus(t`The schedule “${name}” was deleted.`);
      removal.removed(schedule.id);
      await onChanged();
      return undefined;
    } catch (failure) {
      return failureText(i18n, failure, t`The schedule could not be deleted. Try again.`);
    }
  }

  async function exportFile() {
    setError(undefined);
    try {
      const document = await unwrap(
        api.GET("/api/client/servers/{server_id}/schedules/{schedule_id}/export", {
          params: { path: { server_id: server.id, schedule_id: schedule.id } },
        }),
      );
      const text = `${JSON.stringify(document, null, 2)}\n`;
      saveTextFile(exportFileName(name), text, "application/json");
      onStatus(t`“${name}” was exported.`);
    } catch (failure) {
      setError(failureText(i18n, failure, t`The schedule could not be exported. Try again.`));
    }
  }

  const runText = pending === "run" ? t`Starting…` : running ? t`Running…` : t`Run now`;
  return (
    <>
      <TableRow data-schedule={schedule.id} className={cn(stack.row, expanded && "border-b-0")}>
        {/* A long state (paused: permission lost) takes one line where the table has the
            room and wraps in a narrow one instead of widening it. */}
        <TableCell className={cn(stack.cell, stack.wide, "min-w-36 @5xl/rows:whitespace-nowrap")}>
          <ScheduleStateLabel schedule={schedule} />
        </TableCell>
        <TableHead
          scope="row"
          className={cn(
            stack.cell,
            stack.wide,
            "min-w-36 py-2 text-sm font-normal whitespace-normal text-foreground",
          )}
        >
          <span className="flex min-w-0 items-start gap-x-2">
            <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
              <span className="font-semibold break-words" data-schedule-name="">
                {name}
              </span>
              <ScheduleBadges schedule={schedule} withState={false} />
            </span>
            {/* Outside the wrapping group, so a long name does not push it below. */}
            {flagged && (
              <span className="mt-0.5 inline-flex shrink-0 items-center" data-row-flag="">
                <ShieldAlertIcon
                  aria-hidden="true"
                  className={cn("size-4", authorityLost ? "text-destructive" : "text-warning")}
                />
                <span className="sr-only">{t`The details hold a notice.`}</span>
              </span>
            )}
          </span>
          {/* Describes the disabled Run now button; the details say it visibly. */}
          {showBlocked && (
            <span id={reasonId} className="sr-only">
              <Trans>
                You lack the permission of at least one task, so you cannot run, pause or edit this
                schedule.
              </Trans>
            </span>
          )}
          {error !== undefined && (
            <p role="alert" className="mt-1 text-sm break-words text-destructive">
              {error}
            </p>
          )}
        </TableHead>
        <TableCell data-label={t`Cron`} className={cn(stack.cell, "whitespace-nowrap")}>
          <code translate="no" className="font-mono text-xs">
            {schedule.cron}
          </code>
        </TableCell>
        <TableCell data-label={t`Next run`} className={cn(stack.cell, "whitespace-nowrap")}>
          {schedule.active && schedule.next_run_at !== null ? (
            <time dateTime={schedule.next_run_at}>{short(schedule.next_run_at)}</time>
          ) : (
            <span className="whitespace-normal text-muted-foreground">
              {schedule.active ? t`Not planned` : t`None while paused`}
            </span>
          )}
        </TableCell>
        <TableCell
          data-label={t`Last run`}
          // Only the skipped states are sentences; they wrap instead of widening the table.
          className={cn(
            stack.cell,
            schedule.last_run_state?.startsWith("skipped") ? "min-w-40" : "whitespace-nowrap",
          )}
        >
          {schedule.last_run_state !== null ? (
            <RunStatePill state={schedule.last_run_state} />
          ) : (
            <span className="text-muted-foreground">{t`Never`}</span>
          )}
        </TableCell>
        <TableCell className={cn(stack.cell, stack.wide, stack.actions)}>
          <span className={stack.actionsRow}>
            {canUpdate && (
              <Button
                variant="outline"
                size="sm"
                className={rowToggle.mainAction}
                aria-busy={pending === "run"}
                disabled={blocked}
                aria-disabled={pending === "run" || running}
                aria-label={`${runText}: ${name}`}
                {...(showBlocked ? { "aria-describedby": reasonId } : {})}
                onClick={() => void execute()}
              >
                <PlayIcon aria-hidden="true" />
                {/* A table of medium width gives this room to the schedule's name. */}
                <span className="@3xl/rows:@max-5xl/rows:sr-only">{runText}</span>
              </Button>
            )}
            <button
              type="button"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={t`Details of ${name}`}
              onClick={() => setExpanded((open) => !open)}
              className={cn(buttonVariants({ variant: "ghost", size: "icon" }), rowToggle.button)}
            >
              <ChevronDownIcon
                aria-hidden="true"
                className={cn(
                  "transition-transform duration-200 motion-reduce:transition-none",
                  expanded && "rotate-180",
                )}
              />
              <span aria-hidden="true" className={rowToggle.label}>
                {t`Details`}
              </span>
            </button>
            <span className="contents" {...removal.control(schedule.id)}>
              <RowMenu label={t`More actions for ${name}`} triggerRef={menuRef}>
                {canUpdate && (
                  <DropdownMenuItem
                    disabled={blocked || pending === "toggle"}
                    onClick={() => void toggle()}
                  >
                    {schedule.active ? (
                      <PauseIcon aria-hidden="true" />
                    ) : (
                      <PlayIcon aria-hidden="true" />
                    )}
                    {schedule.active ? <Trans>Pause</Trans> : <Trans>Resume</Trans>}
                  </DropdownMenuItem>
                )}
                {canUpdate && (
                  <DropdownMenuItem onClick={() => setDialog("edit")}>
                    <PencilIcon aria-hidden="true" />
                    <Trans>Edit</Trans>
                  </DropdownMenuItem>
                )}
                <DropdownMenuItem onClick={() => void exportFile()}>
                  <FileOutputIcon aria-hidden="true" />
                  <Trans>Export</Trans>
                </DropdownMenuItem>
                {canDelete && <DropdownMenuSeparator />}
                {canDelete && (
                  <DropdownMenuItem variant="destructive" onClick={() => setDialog("delete")}>
                    <Trash2Icon aria-hidden="true" />
                    <Trans>Delete</Trans>
                  </DropdownMenuItem>
                )}
              </RowMenu>
            </span>
          </span>
          {canUpdate && (
            <ScheduleDialog
              server={server}
              schedule={schedule}
              open={dialog === "edit"}
              onOpenChange={(open) => setDialog(open ? "edit" : undefined)}
              finalFocus={menuRef}
              onSaved={async (saved) => {
                onStatus(t`The schedule “${saved.name}” was saved.`);
                await onChanged();
              }}
            />
          )}
          {canDelete && (
            <ConfirmDialog
              open={dialog === "delete"}
              onOpenChange={(open) => setDialog(open ? "delete" : undefined)}
              finalFocus={afterRemoval}
              title={t`Delete ${name}?`}
              description={
                <Trans>
                  The schedule and its run history are removed. A run in progress starts no further
                  task; a task that has already started can still finish.
                </Trans>
              }
              confirmLabel={t`Delete schedule`}
              pendingLabel={t`Deleting…`}
              destructive
              onConfirm={remove}
            />
          )}
        </TableCell>
      </TableRow>
      <TableRow
        id={detailsId}
        hidden={!expanded}
        data-schedule-details={schedule.id}
        className={stack.details}
      >
        <TableCell colSpan={6} className={stack.detailsCell}>
          {expanded && (
            <ScheduleDetails
              server={server}
              schedule={schedule}
              authorityLost={authorityLost}
              blocked={showBlocked}
            />
          )}
        </TableCell>
      </TableRow>
    </>
  );
}

/** The expansion of one row: notices, the tasks and the run history side by side. */
function ScheduleDetails({
  server,
  schedule,
  authorityLost,
  blocked,
}: {
  server: Server;
  schedule: Schedule;
  authorityLost: boolean;
  blocked: boolean;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const local = (iso: string) => formatInZone(iso, schedule.timezone, i18n.locale);
  return (
    <div className="flex min-w-0 flex-col gap-4 whitespace-normal">
      {authorityLost && (
        <Alert data-notice="authority-lost">
          <ShieldAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>Paused because a permission was lost</Trans>
          </AlertTitle>
          <AlertDescription className="break-words">
            {schedule.authority_user_id === user?.id ? (
              <Trans>
                You no longer hold a permission one of its tasks needs, so the schedule stopped and
                was paused. It runs again after someone with every task permission saves it.
              </Trans>
            ) : (
              <Trans>
                The user who last saved it no longer holds a permission one of its tasks needs, so
                the schedule stopped and was paused. Saving it makes it run with your permissions.
              </Trans>
            )}
          </AlertDescription>
        </Alert>
      )}
      {blocked && (
        <p className="text-sm text-muted-foreground" data-note="missing-task-permission">
          <Trans>
            You lack the permission of at least one task, so you cannot run, pause or edit this
            schedule.
          </Trans>
        </p>
      )}
      <dl className="flex flex-wrap gap-x-6 gap-y-1 text-sm tabular-nums">
        <div className="flex min-w-0 items-baseline gap-1.5">
          <dt className="text-muted-foreground">{t`Time zone`}</dt>
          <dd className="min-w-0 break-words">{schedule.timezone}</dd>
        </div>
        <div className="flex min-w-0 items-baseline gap-1.5">
          <dt className="text-muted-foreground">{t`Next run`}</dt>
          <dd className="min-w-0 break-words">
            {schedule.active && schedule.next_run_at !== null ? (
              <time dateTime={schedule.next_run_at}>{local(schedule.next_run_at)}</time>
            ) : schedule.active ? (
              t`Not planned`
            ) : (
              t`None while paused`
            )}
          </dd>
        </div>
        <div className="flex min-w-0 items-baseline gap-1.5">
          <dt className="text-muted-foreground">{t`Last run`}</dt>
          <dd className="min-w-0 break-words">
            {schedule.last_run_at !== null ? (
              <time dateTime={schedule.last_run_at}>{local(schedule.last_run_at)}</time>
            ) : (
              t`Never`
            )}
          </dd>
        </div>
      </dl>
      <div className="grid min-w-0 gap-x-8 gap-y-4 xl:grid-cols-2">
        <section className="flex min-w-0 flex-col gap-2">
          <h3 className="text-xs font-medium text-muted-foreground">{t`Tasks`}</h3>
          <TaskSummary tasks={schedule.tasks} />
        </section>
        <section className="flex min-w-0 flex-col gap-2">
          <h3 className="text-xs font-medium text-muted-foreground">{t`Run history`}</h3>
          <RunHistory server={server} schedule={schedule} />
        </section>
      </div>
    </div>
  );
}

function RunHistory({ server, schedule }: { server: Server; schedule: Schedule }) {
  const { t } = useLingui();
  const query = useQuery({
    queryKey: scheduleKeys.runs(server.id, schedule.id),
    queryFn: () =>
      unwrap(
        api.GET("/api/client/servers/{server_id}/schedules/{schedule_id}/runs", {
          params: { path: { server_id: server.id, schedule_id: schedule.id } },
        }),
      ),
    retry: false,
    refetchInterval: (state) => runHistoryInterval(state.state.data?.data),
  });
  const name = schedule.name;
  if (query.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-2">
        <p role="status" className="sr-only">
          {t`Loading the run history…`}
        </p>
        <Skeleton className="h-16 w-full" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <LoadError
        title={<Trans>The run history could not be loaded</Trans>}
        error={query.error}
        onRetry={() => query.refetch()}
      />
    );
  }
  const runs = query.data.data;
  if (runs.length === 0) {
    return (
      <p className="text-sm text-muted-foreground" data-empty="runs">
        <Trans>This schedule has not run yet.</Trans>
      </p>
    );
  }
  return (
    <ol className="flex flex-col gap-2" aria-label={t`Runs of ${name}`}>
      {runs.map((run) => (
        <RunItem key={run.id} run={run} schedule={schedule} />
      ))}
    </ol>
  );
}

function RunItem({ run, schedule }: { run: ScheduleRun; schedule: Schedule }) {
  const { t, i18n } = useLingui();
  const stepLabel = useStepStateLabel();
  const when = run.started_at ?? run.scheduled_for ?? run.finished_at;
  return (
    <li className="flex min-w-0 flex-col gap-2 rounded-lg border p-3 text-sm" data-run={run.id}>
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="font-medium">
          {run.kind === "manual" ? t`Manual run` : t`Scheduled run`}
        </span>
        <RunStatePill state={run.state} />
        {when !== null && (
          <time dateTime={when} className="text-muted-foreground">
            {formatInZone(when, schedule.timezone, i18n.locale)}
          </time>
        )}
      </div>
      {run.finished_at !== null && (
        <p className="text-muted-foreground">
          {t`Finished ${formatDateTime(run.finished_at, i18n.locale)}`}
        </p>
      )}
      {run.steps.length > 0 && (
        <ol className="flex flex-col gap-1">
          {run.steps
            .toSorted((a, b) => a.sequence - b.sequence)
            .map((step) => {
              const { label, tone } = stepLabel(step.state);
              const code =
                step.error_type !== null ? problemCodeFromType(step.error_type) : undefined;
              const number = step.sequence;
              const paths = deletedPathsOf(schedule, run, step.sequence);
              return (
                <li
                  key={step.sequence}
                  className="flex min-w-0 flex-col gap-0.5"
                  data-step-state={step.state}
                >
                  <span className="flex flex-wrap items-center gap-1.5">
                    <span>{t`Task ${number}`}</span>
                    <Badge dot tone={toneToBadge[tone]}>
                      {label}
                    </Badge>
                  </span>
                  {code !== undefined && (
                    <span className="break-words text-muted-foreground">
                      {problemMessage(i18n, code)}
                    </span>
                  )}
                  {paths !== undefined && <DeletedPaths paths={paths} step={step} />}
                </li>
              );
            })}
        </ol>
      )}
    </li>
  );
}
