// Import a schedule from an exported file: choose the file, read the preview,
// confirm. The page reads and checks the file itself and sends nothing before
// the confirmation except the cron expression, for its next runs. The panel
// checks the document again (S-01); its field errors appear at the same places.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, FileInputIcon } from "lucide-react";
import { type ChangeEvent, type FormEvent, useEffect, useId, useRef, useState } from "react";
import { Fact, Facts } from "@/components/facts";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import {
  SideSheet,
  SideSheetBody,
  SideSheetClose,
  SideSheetContent,
  SideSheetDescription,
  SideSheetFooter,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import { IGNORE_PATTERNS_MAX } from "@/features/backups/backup-model";
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import { CronPreviewList, cronPreviewQueryOptions } from "@/features/schedules/cron-editor";
import {
  IMPORT_BODY_BYTES_MAX,
  IMPORT_FILE_BYTES_MAX,
  type ImportedSchedule,
  type ImportedTask,
  type ImportIssue,
  type ImportResult,
  importDocument,
  readScheduleDocument,
} from "@/features/schedules/schedule-import";
import {
  type Schedule,
  scheduleKeys,
  TASKS_MAX,
  taskPermission,
  utf8Length,
} from "@/features/schedules/schedule-model";
import { CodeText, TaskText } from "@/features/schedules/schedule-ui";
import { useFieldTexts } from "@/features/schedules/task-texts";
import { visibleText } from "@/features/schedules/visible-text";
import type { FocusTarget } from "@/lib/action-focus";
import { ApiError, api, type Server, unwrap } from "@/lib/api";
import { failureText, outcomeUnknown } from "@/lib/form-errors";
import { formatBytes } from "@/lib/format";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

const fileInputClass =
  "h-10 w-full min-w-0 rounded-lg border border-input bg-transparent px-2.5 py-1.5 text-sm outline-none file:me-3 file:h-6 file:rounded-md file:border-0 file:bg-muted file:px-2 file:text-sm file:font-medium file:text-foreground focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 dark:bg-input/30";
/** A longer value of the file is cut in the preview; every allowed value is shorter. */
const SHOWN_CHARS_MAX = 1024;
/** So many problems are listed; the rest is counted. */
const SHOWN_PROBLEMS_MAX = 20;

/** Something that keeps the file from being saved, at its place in the document. */
interface Problem {
  pointer: string;
  text: string;
}

function shown(value: string): string {
  return value.length > SHOWN_CHARS_MAX ? `${value.slice(0, SHOWN_CHARS_MAX)}…` : value;
}

function useIssueText() {
  const { t } = useLingui();
  return ({ pointer, kind }: ImportIssue): string => {
    const field = visibleText(
      shown(pointer.replace(/^\/schedule\//, "").replace(/^tasks\/\d+\//, "")).replace(/^\//, ""),
    );
    switch (kind) {
      case "missing":
        return t`“${field}” is missing.`;
      case "type":
        return t`“${field}” has the wrong type.`;
      case "unknown":
        return t`“${field}” is not a setting of a schedule.`;
      case "value":
        return t`“${field}” has a value that is not allowed.`;
    }
  };
}

/** What the page can tell about the values itself, with the texts of the editor. */
function useValueProblems() {
  const texts = useFieldTexts();
  return (schedule: ImportedSchedule): Problem[] => {
    const found: Problem[] = [];
    const put = (pointer: string, text: string | undefined) => {
      if (text !== undefined) found.push({ pointer, text });
    };
    if (schedule.name !== undefined) put("/schedule/name", texts.name(schedule.name));
    if (schedule.cron !== undefined) put("/schedule/cron", texts.cron(schedule.cron));
    // The panel says whether it knows the zone, but nobody asks it about an empty one.
    if (schedule.timezone === "") put("/schedule/timezone", texts.timezone());
    for (const { pointer, payload } of schedule.tasks) {
      if (payload === undefined) continue;
      if ("command" in payload) put(`${pointer}/payload/command`, texts.command(payload.command));
      if ("backup" in payload) {
        put(`${pointer}/payload/backup/ignored`, texts.ignored(payload.backup.ignored ?? []));
      }
      if ("delete_files" in payload) {
        put(`${pointer}/payload/delete_files`, texts.deletePaths(payload.delete_files, false));
      }
    }
    return found;
  };
}

export function ScheduleImportSheet({
  server,
  disabled,
  describedBy,
  fallbackFocus,
  onImported,
}: {
  server: Server;
  disabled: boolean;
  describedBy?: string | undefined;
  /** Takes the focus when the button is disabled by the time the sheet closes. */
  fallbackFocus: FocusTarget;
  onImported: (saved: Schedule) => Promise<void>;
}) {
  const { t } = useLingui();
  const [open, setOpen] = useState(false);
  // While the import runs the sheet stays: its answer belongs to this file.
  const [pending, setPending] = useState(false);
  const sheetRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  return (
    <SideSheet
      open={open}
      onOpenChange={(next) => {
        if (!next && pending) return;
        setOpen(next);
      }}
      {...(pending ? { dirty: false } : {})}
    >
      <SideSheetTrigger
        ref={triggerRef}
        disabled={disabled}
        {...(describedBy !== undefined ? { "aria-describedby": describedBy } : {})}
        render={<Button variant="outline" />}
      >
        <FileInputIcon aria-hidden="true" />
        <Trans>Import</Trans>
      </SideSheetTrigger>
      <SideSheetContent
        size="lg"
        ref={sheetRef}
        initialFocus={() => firstSheetField(sheetRef.current)}
        finalFocus={() =>
          triggerRef.current?.disabled === true ? fallbackFocus.current : triggerRef.current
        }
      >
        <SideSheetHeader>
          <SideSheetTitle>{t`Import a schedule`}</SideSheetTitle>
          <SideSheetDescription>
            <Trans>
              You see everything the file contains before it is saved. Saving makes you the user
              whose permissions the schedule runs with.
            </Trans>
          </SideSheetDescription>
        </SideSheetHeader>
        {/* Mounted with the sheet, so it opens empty every time. */}
        <ImportForm
          server={server}
          pending={pending}
          onPending={setPending}
          onImported={async (saved) => {
            setPending(false);
            setOpen(false);
            await onImported(saved);
          }}
        />
      </SideSheetContent>
    </SideSheet>
  );
}

function ImportForm({
  server,
  pending,
  onPending: setPending,
  onImported,
}: {
  server: Server;
  pending: boolean;
  onPending: (pending: boolean) => void;
  onImported: (saved: Schedule) => Promise<void>;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const texts = useFieldTexts();
  const issueText = useIssueText();
  const valueProblems = useValueProblems();
  const inputRef = useRef<HTMLInputElement>(null);
  const alertRef = useRef<HTMLDivElement>(null);
  const reading = useRef(0);
  const [result, setResult] = useState<ImportResult | undefined>(undefined);
  const [fileName, setFileName] = useState("");
  const [fileError, setFileError] = useState<string | undefined>(undefined);
  const [refused, setRefused] = useState<readonly Problem[]>([]);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [focusAlert, setFocusAlert] = useState(0);
  useEffect(() => {
    if (focusAlert > 0) alertRef.current?.focus();
  }, [focusAlert]);

  const schedule = result?.kind === "read" ? result.schedule : undefined;
  const document = schedule !== undefined ? importDocument(schedule) : undefined;
  const local: Problem[] =
    result?.kind === "read"
      ? [
          ...result.issues.map((issue) => ({
            pointer: issue.pointer,
            text:
              issue.pointer === "/schedule/tasks" && issue.kind === "value"
                ? texts.tooManyTasks()
                : issueText(issue),
          })),
          ...valueProblems(result.schedule),
        ]
      : [];
  // As it is in the file: the panel judges what would be saved.
  const cron = schedule?.cron ?? "";
  const timezone = schedule?.timezone ?? "";
  const canPreview = timezone !== "" && texts.cron(cron) === undefined;
  const runs = useQuery({ ...cronPreviewQueryOptions(cron, timezone), enabled: canPreview });
  if (runs.error instanceof ApiError) {
    if (runs.error.fieldErrors.some((error) => error.pointer === "/timezone")) {
      local.push({ pointer: "/schedule/timezone", text: texts.timezone() });
    } else if (runs.error.code === "cron_invalid") {
      local.push({ pointer: "/schedule/cron", text: texts.cronInvalid() });
    }
  }
  // The refusal stands at its field; there are no next runs to show then.
  const refusedTimes = local.some(
    ({ pointer }) => pointer === "/schedule/cron" || pointer === "/schedule/timezone",
  );
  const problems = [...local, ...refused];
  const forbidden = (schedule?.tasks ?? []).filter(
    (task) =>
      task.action !== undefined &&
      task.payload !== undefined &&
      !canPerform(user, taskPermission({ action: task.action, payload: task.payload }), server),
  );
  const ready = document !== undefined && problems.length === 0 && forbidden.length === 0;
  const max = formatBytes(IMPORT_FILE_BYTES_MAX, i18n.locale);

  function refusalText(reason: Extract<ImportResult, { kind: "refused" }>["reason"]): string {
    switch (reason) {
      case "too_large":
        return t`The file is larger than ${max}. An exported schedule is much smaller.`;
      case "json":
        return t`The file is not valid JSON.`;
      case "not_schedule":
        return t`The file is not an exported schedule.`;
      case "format":
        return t`The file has a format this panel does not know. Export the schedule again, or update the panel.`;
    }
  }

  async function choose(event: ChangeEvent<HTMLInputElement>) {
    const file = event.currentTarget.files?.[0];
    reading.current += 1;
    const run = reading.current;
    setResult(undefined);
    setRefused([]);
    setFormError(undefined);
    setFileError(undefined);
    if (file === undefined) return;
    setFileName(file.name);
    // The size counts before the first byte is read.
    if (file.size > IMPORT_FILE_BYTES_MAX) {
      setFileError(refusalText("too_large"));
      return;
    }
    let text: string;
    try {
      text = await file.text();
    } catch {
      if (run === reading.current) setFileError(t`The file could not be read. Choose it again.`);
      return;
    }
    if (run !== reading.current) return;
    const read = readScheduleDocument(text);
    if (read.kind === "refused") setFileError(refusalText(read.reason));
    else setResult(read);
  }

  function fail(text: string, found: readonly Problem[] = []) {
    setRefused(found);
    setFormError(text);
    setFocusAlert((count) => count + 1);
  }

  function panelProblem(pointer: string, code: string): Problem {
    const task = /^\/schedule\/tasks\/(\d+)\/action$/.exec(pointer);
    if (task !== null && schedule?.tasks[Number(task[1])]?.action === "delete_files") {
      return { pointer, text: texts.deleteFilesUnavailable() };
    }
    if (code === "cron_invalid") return { pointer, text: texts.cronInvalid() };
    if (pointer === "/schedule/timezone") return { pointer, text: texts.timezone() };
    return { pointer, text: issueText({ pointer, kind: "value" }) };
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    if (schedule === undefined) {
      setFileError((current) => current ?? t`Choose an exported schedule.`);
      inputRef.current?.focus();
      return;
    }
    if (!ready || document === undefined) {
      fail(t`The file has problems. Nothing was saved.`, refused);
      return;
    }
    if (utf8Length(JSON.stringify(document)) > IMPORT_BODY_BYTES_MAX) {
      const limit = formatBytes(IMPORT_BODY_BYTES_MAX, i18n.locale);
      fail(t`The schedule is larger than the ${limit} the panel accepts. Nothing was saved.`);
      return;
    }
    setPending(true);
    setFormError(undefined);
    let saved: Schedule;
    try {
      saved = await unwrap(
        api.POST("/api/client/servers/{server_id}/schedules/import", {
          params: { path: { server_id: server.id } },
          body: document,
        }),
      );
    } catch (error) {
      setPending(false);
      if (error instanceof ApiError && error.fieldErrors.length > 0) {
        fail(
          t`The panel did not accept the file. Nothing was saved.`,
          error.fieldErrors.map((field) => panelProblem(field.pointer, field.code)),
        );
      } else if (error instanceof ApiError && error.code === "forbidden") {
        fail(
          t`You lack a permission this schedule needs: the schedule permission or the permission of one of its tasks.`,
        );
      } else if (outcomeUnknown(error)) {
        // The operation has no Idempotency-Key, so a second try could save it twice.
        void queryClient.invalidateQueries({ queryKey: scheduleKeys.server(server.id) });
        const name = visibleText(document.schedule.name);
        fail(
          t`No answer came from the panel, so it is unknown whether the schedule was saved. Close this and look for “${name}” in the list before you import it again.`,
        );
      } else {
        fail(failureText(i18n, error, t`The schedule could not be imported. Try again.`));
      }
      return;
    }
    await onImported(saved);
  }

  const count = problems.length;
  return (
    <form
      noValidate
      onSubmit={(event) => void submit(event)}
      className="flex min-h-0 min-w-0 flex-1 flex-col"
    >
      <SideSheetBody className="gap-6" onFocus={revealFocused}>
        {formError !== undefined && (
          <Alert variant="destructive" ref={alertRef} tabIndex={-1} className="outline-none">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription className="break-words">{formError}</AlertDescription>
          </Alert>
        )}
        <div className="flex flex-col gap-2">
          <Label htmlFor={`${id}-file`}>
            <Trans>Schedule file</Trans>
          </Label>
          <input
            ref={inputRef}
            id={`${id}-file`}
            type="file"
            accept=".json,application/json"
            disabled={pending}
            // Choosing the corrected file under the same name must count as a change.
            onClick={(event) => {
              event.currentTarget.value = "";
            }}
            onChange={(event) => void choose(event)}
            className={fileInputClass}
            aria-invalid={fileError !== undefined}
            aria-describedby={
              fileError !== undefined ? `${id}-file-hint ${id}-file-error` : `${id}-file-hint`
            }
          />
          <p id={`${id}-file-hint`} className="text-sm text-muted-foreground">
            <Trans>
              A .json file from “Export” in the menu of a schedule, up to {max}. It can come from
              another server or panel.
            </Trans>
          </p>
          {fileError !== undefined && (
            <p
              id={`${id}-file-error`}
              role="alert"
              className="text-sm break-words text-destructive"
            >
              {fileError}
            </p>
          )}
        </div>
        <p role="status" className="sr-only">
          {schedule === undefined
            ? ""
            : count === 0
              ? t`The preview is ready. No problems found.`
              : t`The preview is ready. Problems found: ${count}.`}
        </p>
        {schedule !== undefined && (
          <Preview
            fileName={fileName}
            schedule={schedule}
            problems={problems}
            forbidden={forbidden}
            cron={canPreview && !refusedTimes ? cron : undefined}
            timezone={timezone}
          />
        )}
      </SideSheetBody>
      <SideSheetFooter>
        <SideSheetClose render={<Button type="button" variant="outline" aria-disabled={pending} />}>
          <Trans>Cancel</Trans>
        </SideSheetClose>
        <Button type="submit" aria-busy={pending} aria-disabled={pending || !ready}>
          {pending ? <Trans>Importing…</Trans> : <Trans>Import schedule</Trans>}
        </Button>
      </SideSheetFooter>
    </form>
  );
}

function Preview({
  fileName,
  schedule,
  problems,
  forbidden,
  cron,
  timezone,
}: {
  fileName: string;
  schedule: ImportedSchedule;
  problems: readonly Problem[];
  forbidden: readonly ImportedTask[];
  /** Set when there are next runs to ask the panel for. */
  cron: string | undefined;
  timezone: string;
}) {
  const { t } = useLingui();
  const headingId = useId();
  const taskNumber = (number: number) => t`Task ${number}`;
  const placed = new Set<Problem>();
  const at = (pointer: string, below = false) => {
    const found = problems.filter(
      (problem) =>
        problem.pointer === pointer || (below && problem.pointer.startsWith(`${pointer}/`)),
    );
    for (const problem of found) placed.add(problem);
    return found;
  };
  const facts = [
    { term: t`Name`, value: schedule.name, problems: at("/schedule/name") },
    { term: t`Cron expression`, value: schedule.cron, code: true, problems: at("/schedule/cron") },
    { term: t`Time zone`, value: schedule.timezone, problems: at("/schedule/timezone") },
    {
      term: t`Active`,
      value: schedule.active
        ? t`Yes, it runs on its own as soon as it is saved`
        : t`No, it is saved paused`,
      problems: at("/schedule/active"),
    },
    {
      term: t`Only when the server is online`,
      value: schedule.onlyWhenOnline ? t`Yes` : t`No`,
      problems: at("/schedule/only_when_online"),
    },
  ];
  const listProblems = at("/schedule/tasks");
  const tasks = schedule.tasks
    .map((task) => ({ task, problems: at(task.pointer, true) }))
    .toSorted((a, b) => (a.task.sequence ?? TASKS_MAX) - (b.task.sequence ?? TASKS_MAX));
  const rest = problems.filter((problem) => !placed.has(problem));
  return (
    <section
      aria-labelledby={headingId}
      className="flex min-w-0 flex-col gap-4"
      data-import-preview={problems.length === 0 ? "ok" : "problems"}
    >
      <h3 id={headingId} className="font-semibold">
        <Trans>Preview</Trans>
      </h3>
      {problems.length > 0 && (
        <Alert variant="destructive" data-notice="import-problems">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>The file cannot be imported like this</Trans>
          </AlertTitle>
          <AlertDescription className="break-words">
            <p>
              <Trans>Correct the marked places in the file and choose it again.</Trans>
            </p>
            <ProblemList problems={rest} />
          </AlertDescription>
        </Alert>
      )}
      {forbidden.length > 0 && (
        <Alert data-notice="forbidden-tasks">
          <CircleAlertIcon aria-hidden="true" />
          <AlertTitle>
            <Trans>You cannot save this schedule</Trans>
          </AlertTitle>
          <AlertDescription className="break-words">
            <Trans>
              It contains tasks you do not have permission for (marked below). Only someone who may
              run every task can import it.
            </Trans>
          </AlertDescription>
        </Alert>
      )}
      <Facts>
        <Fact label={t`File`}>{visibleText(fileName)}</Fact>
        {facts.map((fact) => (
          <Fact key={fact.term} label={fact.term}>
            {fact.value === undefined ? (
              "–"
            ) : fact.code === true ? (
              <CodeText>{shown(fact.value)}</CodeText>
            ) : (
              <span className="whitespace-pre-wrap">{visibleText(shown(fact.value))}</span>
            )}
            <ProblemList problems={fact.problems} />
          </Fact>
        ))}
      </Facts>
      {cron !== undefined && <CronPreviewList cron={cron} timezone={timezone} />}
      <section className="flex min-w-0 flex-col gap-2">
        <h4 className="text-sm font-medium">
          <Trans>Tasks</Trans>
        </h4>
        <ProblemList problems={listProblems} />
        {tasks.length === 0 && listProblems.length === 0 && (
          <p className="text-sm text-muted-foreground">
            <Trans>No tasks: a run does nothing.</Trans>
          </p>
        )}
        <ol className="flex min-w-0 flex-col gap-2">
          {tasks.map(({ task, problems: found }) => (
            <li
              key={task.pointer}
              className="min-w-0 rounded-lg border p-3 text-sm break-words"
              data-import-task={task.action ?? "unknown"}
            >
              {task.sequence !== undefined && (
                <span className="text-muted-foreground tabular-nums">
                  {taskNumber(task.sequence)}{" "}
                </span>
              )}
              {task.action !== undefined &&
              task.payload !== undefined &&
              task.offset !== undefined ? (
                <TaskText
                  action={task.action}
                  payload={shownPayload(task.payload)}
                  offset={task.offset}
                  continues={task.continueOnFailure}
                  complete
                />
              ) : (
                <span className="font-medium">
                  <Trans>This task cannot be read</Trans>
                </span>
              )}
              {forbidden.includes(task) && (
                <p className="text-destructive">
                  <Trans>You do not have the permission for this task.</Trans>
                </p>
              )}
              <ProblemList problems={found} />
            </li>
          ))}
        </ol>
      </section>
    </section>
  );
}

/** A payload whose texts are cut like every other; a list too long to be saved ends early. */
function shownPayload(payload: NonNullable<ImportedTask["payload"]>) {
  const entries = (list: readonly string[]) => list.slice(0, IGNORE_PATTERNS_MAX).map(shown);
  if ("command" in payload) return { command: shown(payload.command) };
  if ("delete_files" in payload) return { delete_files: entries(payload.delete_files) };
  if ("backup" in payload) return { backup: { ignored: entries(payload.backup.ignored ?? []) } };
  return payload;
}

function ProblemList({ problems }: { problems: readonly Problem[] }) {
  const { t } = useLingui();
  const texts = [...new Set(problems.map((problem) => problem.text))];
  if (texts.length === 0) return null;
  const more = texts.length - SHOWN_PROBLEMS_MAX;
  return (
    <ul className="flex flex-col gap-0.5 text-sm break-words text-destructive" data-problems="">
      {texts.slice(0, SHOWN_PROBLEMS_MAX).map((text) => (
        <li key={text}>{text}</li>
      ))}
      {more > 0 && <li>{t`More problems: ${more}`}</li>}
    </ul>
  );
}
