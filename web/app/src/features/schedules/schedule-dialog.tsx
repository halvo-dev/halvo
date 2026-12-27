// Create or edit one schedule (SPEC-0007 AC-15, D3–D5, D13, D63): name, cron
// with presets and the API preview, time zone, flags and up to ten ordered
// tasks. Every task action is gated by its permission; a schedule that holds a
// task the caller may not run cannot be saved by them (D63), so the form says
// so instead of failing with 403. The panel checks every field again (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  CircleAlertIcon,
  PencilIcon,
  PlusIcon,
  Trash2Icon,
} from "lucide-react";
import {
  type FormEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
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
import { parseIgnored } from "@/features/backups/backup-model";
import { firstSheetField, revealFocused } from "@/features/backups/sheet-focus";
import { checkboxClass, selectClass, textareaClass } from "@/features/eggs/form-fields";
import { CronEditor } from "@/features/schedules/cron-editor";
import {
  browserTimeZone,
  DELETE_PATHS_MAX,
  draftFromTask,
  draftPayload,
  emptyDraft,
  OFFSET_MAX,
  POWER_ACTIONS,
  type PowerAction,
  parseDeletePaths,
  parseOffset,
  powerPermission,
  type Schedule,
  TASK_ACTIONS,
  TASKS_MAX,
  type TaskAction,
  type TaskCreate,
  type TaskDraft,
  taskPermission,
} from "@/features/schedules/schedule-model";
import { useTaskLabels } from "@/features/schedules/schedule-ui";
import { useFieldTexts } from "@/features/schedules/task-texts";
import { ApiError, api, type Server, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { useCurrentUser } from "@/lib/session";

type FieldErrors = Record<string, string>;

function toTaskCreate(draft: TaskDraft, sequence: number): TaskCreate {
  const offset = parseOffset(draft.offset) ?? 0;
  const common = { sequence, offset_seconds: offset, continue_on_failure: draft.continueOnFailure };
  const payload = draftPayload(draft, parseIgnored(draft.ignored));
  if ("power" in payload) return { ...common, action: "power", payload };
  if ("command" in payload) return { ...common, action: "command", payload };
  if ("delete_files" in payload) return { ...common, action: "delete_files", payload };
  return { ...common, action: "backup", payload };
}

/** Whether the caller may give a task this action (power: any power permission). */
function actionAllowed(
  action: TaskAction,
  holds: (key: Parameters<typeof canPerform>[1]) => boolean,
) {
  switch (action) {
    case "power":
      return POWER_ACTIONS.some((power) => holds(powerPermission(power)));
    case "command":
      return holds("server.console.command");
    case "backup":
      return holds("server.backups.create");
    case "delete_files":
      return holds("server.files.delete");
  }
}

export function ScheduleDialog({
  server,
  schedule,
  disabled = false,
  describedBy,
  onSaved,
  open: openProp,
  onOpenChange,
  finalFocus,
}: {
  server: Server;
  /** Absent: create a new schedule. */
  schedule?: Schedule;
  disabled?: boolean;
  describedBy?: string | undefined;
  onSaved: (saved: Schedule, created: boolean) => Promise<void>;
  /**
   * TASK-0303: controlled mode for a row menu entry. The dialog renders no
   * trigger and is open while this is true.
   */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  /** Where the focus goes on close in controlled mode (the menu button). */
  finalFocus?: RefObject<HTMLElement | null>;
}) {
  const { t, i18n } = useLingui();
  const user = useCurrentUser();
  const labels = useTaskLabels();
  const texts = useFieldTexts();
  const id = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const formRef = useRef<HTMLFormElement>(null);
  const addRef = useRef<HTMLButtonElement>(null);
  const controlled = openProp !== undefined;
  const [ownOpen, setOwnOpen] = useState(false);
  const open = controlled ? openProp : ownOpen;
  function setOpen(next: boolean) {
    if (!controlled) setOwnOpen(next);
    onOpenChange?.(next);
  }
  const [name, setName] = useState("");
  const [cron, setCron] = useState("");
  const [timezone, setTimezone] = useState("UTC");
  const [active, setActive] = useState(true);
  const [onlyWhenOnline, setOnlyWhenOnline] = useState(false);
  const [tasks, setTasks] = useState<TaskDraft[]>([]);
  const [errors, setErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [pending, setPending] = useState(false);
  const holds = (permission: Parameters<typeof canPerform>[1]) =>
    canPerform(user, permission, server);
  const editing = schedule !== undefined;
  const scheduleName = schedule?.name ?? "";

  function reset() {
    setName(schedule?.name ?? "");
    setCron(schedule?.cron ?? "0 4 * * *");
    setTimezone(schedule?.timezone ?? browserTimeZone());
    setActive(schedule?.active ?? true);
    setOnlyWhenOnline(schedule?.only_when_online ?? false);
    setTasks(
      schedule !== undefined
        ? schedule.tasks.toSorted((a, b) => a.sequence - b.sequence).map(draftFromTask)
        : [],
    );
    setErrors({});
    setFormError(undefined);
  } // The form is filled each time the dialog opens, from its trigger or a row menu.
  const [shownOpen, setShownOpen] = useState(open);
  if (open !== shownOpen) {
    setShownOpen(open);
    if (open) reset();
  }

  const forbiddenTasks = tasks.filter(
    (draft) => !holds(taskPermission({ action: draft.action, payload: draftPayload(draft, []) })),
  );

  function update(key: string, change: Partial<TaskDraft>) {
    setTasks((current) =>
      current.map((draft) => (draft.key === key ? { ...draft, ...change } : draft)),
    );
  }

  // Focus moves once React has committed the reordered rows (no delayed
  // frame callback that could steal the focus from typing that follows).
  const pendingFocus = useRef<string | undefined>(undefined);
  // biome-ignore lint/correctness/useExhaustiveDependencies: a committed task change is the trigger
  useEffect(() => {
    const selector = pendingFocus.current;
    if (selector === undefined) return;
    pendingFocus.current = undefined;
    if (selector === "add") addRef.current?.focus();
    else formRef.current?.querySelector<HTMLElement>(selector)?.focus();
  }, [tasks]);

  function focusLater(selector: string) {
    pendingFocus.current = selector;
  }

  function move(key: string, delta: -1 | 1) {
    const index = tasks.findIndex((draft) => draft.key === key);
    const target = index + delta;
    if (index === -1 || target < 0 || target >= tasks.length) return;
    const next = [...tasks];
    const [moved] = next.splice(index, 1);
    if (moved === undefined) return;
    next.splice(target, 0, moved);
    setTasks(next);
    // Keep the focus on the moved task; at the edge the other direction stays usable.
    const atEdge = target === 0 || target === next.length - 1;
    const direction = atEdge ? (delta === -1 ? "down" : "up") : delta === -1 ? "up" : "down";
    focusLater(`[data-task-key="${key}"] [data-move="${direction}"]`);
  }

  function remove(key: string) {
    const index = tasks.findIndex((draft) => draft.key === key);
    const next = tasks.filter((draft) => draft.key !== key);
    setTasks(next);
    const neighbour = next[Math.min(index, next.length - 1)];
    if (neighbour !== undefined) focusLater(`[data-task-key="${neighbour.key}"] select`);
    else focusLater("add");
  }

  function add() {
    if (tasks.length >= TASKS_MAX) return;
    const action = TASK_ACTIONS.find((candidate) => actionAllowed(candidate, holds)) ?? "command";
    const draft = emptyDraft(action);
    const firstPower = POWER_ACTIONS.find((power) => holds(powerPermission(power)));
    if (action === "power" && firstPower !== undefined) draft.power = firstPower;
    setTasks([...tasks, draft]);
    focusLater(`[data-task-key="${draft.key}"] select`);
  }

  function validate(): FieldErrors {
    const next: FieldErrors = {};
    const put = (field: string, text: string | undefined) => {
      if (text !== undefined) next[field] = text;
    };
    put("name", texts.name(name.trim()));
    put("cron", texts.cron(cron.trim()));
    if (tasks.length > TASKS_MAX) next.tasks = t`A schedule can have at most 10 tasks.`;
    for (const draft of tasks) {
      const { key } = draft;
      if (draft.action === "command") put(`${key}:command`, texts.command(draft.command));
      if (draft.action === "backup") {
        put(`${key}:ignored`, texts.ignored(parseIgnored(draft.ignored)));
      }
      if (draft.action === "delete_files") {
        put(`${key}:deleteFiles`, texts.deletePaths(parseDeletePaths(draft.deleteFiles)));
      }
      if (parseOffset(draft.offset) === undefined) put(`${key}:offset`, texts.offset());
    }
    return next;
  }

  function fieldForPointer(pointer: string): string | undefined {
    if (pointer === "/name") return "name";
    if (pointer === "/cron") return "cron";
    if (pointer === "/timezone") return "timezone";
    if (pointer === "/tasks") return "tasks";
    const match = /^\/tasks\/(\d+)(?:\/(.*))?$/.exec(pointer);
    if (match === null) return undefined;
    const draft = tasks[Number(match[1])];
    if (draft === undefined) return "tasks";
    const rest = match[2] ?? "";
    if (rest.startsWith("payload/command")) return `${draft.key}:command`;
    if (rest.startsWith("payload/backup")) return `${draft.key}:ignored`;
    if (rest.startsWith("payload/delete_files")) return `${draft.key}:deleteFiles`;
    if (rest.startsWith("payload/power")) return `${draft.key}:power`;
    if (rest === "offset_seconds") return `${draft.key}:offset`;
    if (rest === "sequence") return `${draft.key}:sequence`;
    // A node without delete-files tasks is reported at the task's action.
    if (rest === "action" && draft.action === "delete_files") return `${draft.key}:unavailable`;
    return `${draft.key}:action`;
  }

  function textForField(field: string, code: string): string {
    if (field === "name") return t`Enter a name with 1 to 191 characters.`;
    if (field === "cron")
      return code === "cron_invalid" ? texts.cronInvalid() : t`Enter a valid cron expression.`;
    if (field === "timezone") return texts.timezone();
    if (field === "tasks") return t`A schedule can have at most 10 tasks.`;
    if (field.endsWith(":command")) return t`The panel did not accept this command.`;
    if (field.endsWith(":deleteFiles")) return t`The panel did not accept these paths.`;
    if (field.endsWith(":unavailable")) return texts.deleteFilesUnavailable();
    if (field.endsWith(":ignored")) return t`The ignore list is not valid.`;
    if (field.endsWith(":offset")) return texts.offset();
    if (field.endsWith(":sequence"))
      return t`Two tasks have the same position. Reload and try again.`;
    return t`The panel did not accept this task.`;
  }

  // Errors of the panel are focused once rendered, so the field's description
  // (with the error) is announced; the summary above is an alert.
  const focusAfterErrors = useRef<FieldErrors | undefined>(undefined);
  // biome-ignore lint/correctness/useExhaustiveDependencies: rendered errors are the trigger
  useEffect(() => {
    const found = focusAfterErrors.current;
    if (found === undefined) return;
    focusAfterErrors.current = undefined;
    focusFirst(found);
  }, [errors]);

  function focusFirst(found: FieldErrors) {
    const first = Object.keys(found)[0];
    if (first === undefined) return;
    const selector =
      first === "name" || first === "cron" || first === "timezone"
        ? `[name="${first}"]`
        : first === "tasks"
          ? "[data-add-task]"
          : `[data-field="${first.replace(/:unavailable$/, ":action")}"]`;
    formRef.current?.querySelector<HTMLElement>(selector)?.focus();
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    if (forbiddenTasks.length > 0) {
      setFormError(t`You can only save this schedule with the permission of every task in it.`);
      return;
    }
    const found = validate();
    setErrors(found);
    setFormError(undefined);
    if (Object.keys(found).length > 0) {
      focusFirst(found);
      return;
    }
    const body = {
      name: name.trim(),
      cron: cron.trim(),
      timezone,
      active,
      only_when_online: onlyWhenOnline,
      tasks: tasks.map((draft, index) => toTaskCreate(draft, index + 1)),
    };
    setPending(true);
    try {
      const saved =
        schedule === undefined
          ? await unwrap(
              api.POST("/api/client/servers/{server_id}/schedules", {
                params: { path: { server_id: server.id } },
                body,
              }),
            )
          : await unwrap(
              api.PATCH("/api/client/servers/{server_id}/schedules/{schedule_id}", {
                params: { path: { server_id: server.id, schedule_id: schedule.id } },
                body,
              }),
            );
      setOpen(false);
      await onSaved(saved, schedule === undefined);
    } catch (error) {
      if (
        error instanceof ApiError &&
        (error.code === "validation_failed" || error.code === "cron_invalid") &&
        error.fieldErrors.length > 0
      ) {
        const mapped: FieldErrors = {};
        let unmapped = false;
        for (const fieldError of error.fieldErrors) {
          const field = fieldForPointer(fieldError.pointer);
          if (field === undefined) unmapped = true;
          else mapped[field] ??= textForField(field, error.code ?? fieldError.code);
        }
        setErrors(mapped);
        setFormError(
          unmapped
            ? failureText(i18n, error, "")
            : t`The panel did not accept the schedule. Check the marked fields.`,
        );
        focusAfterErrors.current = mapped;
      } else if (error instanceof ApiError && error.code === "cron_invalid") {
        const mapped = { cron: textForField("cron", "cron_invalid") };
        setErrors(mapped);
        setFormError(t`The panel did not accept the schedule. Check the marked fields.`);
        focusAfterErrors.current = mapped;
      } else if (error instanceof ApiError && error.code === "forbidden") {
        setFormError(
          t`You lack a permission this schedule needs: the schedule permission or the permission of one of its tasks.`,
        );
      } else {
        setFormError(
          failureText(
            i18n,
            error,
            t`The schedule could not be saved. Check your connection and try again.`,
          ),
        );
      }
    } finally {
      setPending(false);
    }
  }

  const described = (field: string, hint?: string) =>
    [hint, errors[field] !== undefined ? `${id}-${field}-error` : undefined]
      .filter((value) => value !== undefined)
      .join(" ") || undefined;
  const errorText = (field: string) =>
    errors[field] !== undefined ? (
      <p id={`${id}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[field]}
      </p>
    ) : null;

  return (
    <SideSheet open={open} onOpenChange={setOpen}>
      {!controlled && (
        <SideSheetTrigger
          ref={triggerRef}
          disabled={disabled}
          {...(editing ? { "aria-label": t`Edit ${scheduleName}` } : {})}
          {...(describedBy !== undefined ? { "aria-describedby": describedBy } : {})}
          render={<Button variant={editing ? "outline" : "default"} />}
        >
          {editing ? <PencilIcon aria-hidden="true" /> : <PlusIcon aria-hidden="true" />}
          {editing ? <Trans>Edit</Trans> : <Trans>Create schedule</Trans>}
        </SideSheetTrigger>
      )}
      {/* TASK-0306 (density rule 7): a schedule with its tasks is longer than
          the lg dialog, so it opens in a side sheet; the actions stay in view. */}
      <SideSheetContent
        size="lg"
        finalFocus={finalFocus ?? triggerRef}
        ref={sheetRef}
        initialFocus={() => firstSheetField(sheetRef.current)}
      >
        <form
          ref={formRef}
          noValidate
          onSubmit={(event) => void submit(event)}
          className="flex min-h-0 min-w-0 flex-1 flex-col"
        >
          <SideSheetHeader>
            <SideSheetTitle>
              {editing ? t`Edit ${scheduleName}` : t`Create a schedule`}
            </SideSheetTitle>
            <SideSheetDescription>
              <Trans>
                The tasks run in order. Saving makes you the user whose permissions the schedule
                runs with.
              </Trans>
            </SideSheetDescription>
          </SideSheetHeader>
          <SideSheetBody className="gap-6" onFocus={revealFocused}>
            {formError !== undefined && (
              <Alert variant="destructive">
                <CircleAlertIcon aria-hidden="true" />
                <AlertDescription className="break-words">{formError}</AlertDescription>
              </Alert>
            )}
            {forbiddenTasks.length > 0 && (
              <Alert data-notice="forbidden-tasks">
                <CircleAlertIcon aria-hidden="true" />
                <AlertTitle>
                  <Trans>You cannot save this schedule</Trans>
                </AlertTitle>
                <AlertDescription className="break-words">
                  <Trans>
                    It contains tasks you do not have permission for (marked below). Only someone
                    who may run every task can change the schedule.
                  </Trans>
                </AlertDescription>
              </Alert>
            )}
            <div className="flex flex-col gap-2">
              <Label htmlFor={`${id}-name`}>
                <Trans>Name</Trans>
              </Label>
              <Input
                id={`${id}-name`}
                name="name"
                value={name}
                onChange={(event) => setName(event.currentTarget.value)}
                autoComplete="off"
                className="h-10"
                aria-invalid={errors.name !== undefined}
                aria-describedby={described("name")}
              />
              {errorText("name")}
            </div>
            <CronEditor
              formId={id}
              cron={cron}
              timezone={timezone}
              onCronChange={setCron}
              onTimezoneChange={setTimezone}
              cronError={errors.cron}
              timezoneError={errors.timezone}
            />
            <fieldset className="flex flex-col gap-3">
              <legend className="mb-2 font-semibold">
                <Trans>Options</Trans>
              </legend>
              <Check
                id={`${id}-active`}
                checked={active}
                onChange={setActive}
                label={t`Active`}
                hint={t`A paused schedule does not run on its own; you can still run it now.`}
              />
              <Check
                id={`${id}-online`}
                checked={onlyWhenOnline}
                onChange={setOnlyWhenOnline}
                label={t`Only when the server is online`}
                hint={t`When the server is not running at the start of a run, the run is skipped.`}
              />
            </fieldset>
            <fieldset
              className="flex min-w-0 flex-col gap-3"
              aria-describedby={described("tasks", `${id}-tasks-hint`)}
            >
              <legend className="mb-2 font-semibold">
                <Trans>Tasks</Trans>
              </legend>
              <p id={`${id}-tasks-hint`} className="text-sm text-muted-foreground">
                <Trans>
                  Up to 10 tasks, or fewer if the panel is set so. A failed task stops the run
                  unless it continues on failure.
                </Trans>
              </p>
              {errorText("tasks")}
              {tasks.length === 0 ? (
                <p className="text-sm text-muted-foreground" data-empty="tasks">
                  <Trans>No tasks yet. A run without tasks does nothing.</Trans>
                </p>
              ) : (
                <ol className="flex flex-col gap-3">
                  {tasks.map((draft, index) => (
                    <TaskRow
                      key={draft.key}
                      formId={id}
                      draft={draft}
                      index={index}
                      count={tasks.length}
                      errors={errors}
                      holds={holds}
                      labels={labels}
                      onChange={(change) => update(draft.key, change)}
                      onMove={(delta) => move(draft.key, delta)}
                      onRemove={() => remove(draft.key)}
                    />
                  ))}
                </ol>
              )}
              <div className="flex flex-col items-start gap-1">
                <Button
                  ref={addRef}
                  type="button"
                  variant="outline"
                  data-add-task=""
                  disabled={
                    tasks.length >= TASKS_MAX || !TASK_ACTIONS.some((a) => actionAllowed(a, holds))
                  }
                  aria-describedby={tasks.length >= TASKS_MAX ? `${id}-tasks-full` : undefined}
                  onClick={add}
                >
                  <PlusIcon aria-hidden="true" />
                  <Trans>Add task</Trans>
                </Button>
                {tasks.length >= TASKS_MAX && (
                  <p id={`${id}-tasks-full`} className="text-sm text-muted-foreground">
                    <Trans>The schedule has the maximum of 10 tasks.</Trans>
                  </p>
                )}
              </div>
            </fieldset>
          </SideSheetBody>
          <SideSheetFooter>
            <SideSheetClose render={<Button type="button" variant="outline" />}>
              <Trans>Cancel</Trans>
            </SideSheetClose>
            <Button
              type="submit"
              aria-busy={pending}
              aria-disabled={pending || forbiddenTasks.length > 0}
            >
              {pending ? (
                <Trans>Saving…</Trans>
              ) : editing ? (
                <Trans>Save schedule</Trans>
              ) : (
                <Trans>Create schedule</Trans>
              )}
            </Button>
          </SideSheetFooter>
        </form>
      </SideSheetContent>
    </SideSheet>
  );
}

function Check({
  id,
  checked,
  onChange,
  label,
  hint,
}: {
  id: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  label: string;
  hint: string;
}) {
  return (
    <div className="flex flex-col gap-1">
      <Label htmlFor={id} className="w-fit cursor-pointer leading-snug">
        <input
          id={id}
          type="checkbox"
          className={checkboxClass}
          checked={checked}
          onChange={(event) => onChange(event.currentTarget.checked)}
          aria-describedby={`${id}-hint`}
        />
        {label}
      </Label>
      <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
        {hint}
      </p>
    </div>
  );
}

function TaskRow({
  formId,
  draft,
  index,
  count,
  errors,
  holds,
  labels,
  onChange,
  onMove,
  onRemove,
}: {
  formId: string;
  draft: TaskDraft;
  index: number;
  count: number;
  errors: FieldErrors;
  holds: (permission: Parameters<typeof canPerform>[1]) => boolean;
  labels: ReturnType<typeof useTaskLabels>;
  onChange: (change: Partial<TaskDraft>) => void;
  onMove: (delta: -1 | 1) => void;
  onRemove: () => void;
}) {
  const { t } = useLingui();
  const base = `${formId}-${draft.key}`;
  const number = index + 1;
  const allowed = holds(taskPermission({ action: draft.action, payload: draftPayload(draft, []) }));
  const fieldError = (field: string): ReactNode =>
    errors[`${draft.key}:${field}`] !== undefined ? (
      <p id={`${base}-${field}-error`} className="text-sm break-words text-destructive">
        {errors[`${draft.key}:${field}`]}
      </p>
    ) : null;
  const describedBy = (field: string, hint?: string) =>
    [hint, errors[`${draft.key}:${field}`] !== undefined ? `${base}-${field}-error` : undefined]
      .filter((value) => value !== undefined)
      .join(" ") || undefined;

  return (
    <li
      className="flex min-w-0 flex-col gap-3 rounded-lg border p-3"
      data-task-key={draft.key}
      data-task-allowed={allowed ? "true" : "false"}
    >
      <fieldset className="flex min-w-0 flex-col gap-3">
        <legend className="text-sm font-semibold">{t`Task ${number}`}</legend>
        {!allowed && (
          <p className="text-sm text-destructive" id={`${base}-forbidden`}>
            <Trans>You do not have the permission for this task.</Trans>
          </p>
        )}
        <div className="grid min-w-0 gap-3 sm:grid-cols-2">
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${base}-action`}>
              <Trans>Action</Trans>
            </Label>
            <select
              id={`${base}-action`}
              data-field={`${draft.key}:action`}
              className={selectClass}
              value={draft.action}
              aria-invalid={
                (errors[`${draft.key}:action`] ?? errors[`${draft.key}:unavailable`]) !== undefined
              }
              aria-describedby={
                [
                  describedBy("action", allowed ? undefined : `${base}-forbidden`),
                  describedBy("unavailable"),
                ]
                  .filter((value) => value !== undefined)
                  .join(" ") || undefined
              }
              onChange={(event) => {
                const action = event.currentTarget.value as TaskAction;
                const change: Partial<TaskDraft> = { action };
                if (action === "power" && !holds(powerPermission(draft.power))) {
                  const first = POWER_ACTIONS.find((power) => holds(powerPermission(power)));
                  if (first !== undefined) change.power = first;
                }
                onChange(change);
              }}
            >
              {TASK_ACTIONS.map((action) => {
                const permitted = actionAllowed(action, holds);
                return (
                  <option
                    key={action}
                    value={action}
                    disabled={!permitted && draft.action !== action}
                  >
                    {permitted
                      ? labels.action(action)
                      : t`${labels.action(action)} (no permission)`}
                  </option>
                );
              })}
            </select>
            {fieldError("action")}
            {fieldError("unavailable")}
          </div>
          {draft.action === "power" && (
            <div className="flex min-w-0 flex-col gap-2">
              <Label htmlFor={`${base}-power`}>
                <Trans>Power action</Trans>
              </Label>
              <select
                id={`${base}-power`}
                data-field={`${draft.key}:power`}
                className={selectClass}
                value={draft.power}
                aria-describedby={describedBy("power")}
                onChange={(event) => onChange({ power: event.currentTarget.value as PowerAction })}
              >
                {POWER_ACTIONS.map((power) => {
                  const permitted = holds(powerPermission(power));
                  return (
                    <option
                      key={power}
                      value={power}
                      disabled={!permitted && draft.power !== power}
                    >
                      {permitted ? labels.power(power) : t`${labels.power(power)} (no permission)`}
                    </option>
                  );
                })}
              </select>
              {fieldError("power")}
            </div>
          )}
        </div>
        {draft.action === "command" && (
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${base}-command`}>
              <Trans>Console command</Trans>
            </Label>
            <Input
              id={`${base}-command`}
              data-field={`${draft.key}:command`}
              value={draft.command}
              onChange={(event) => onChange({ command: event.currentTarget.value })}
              autoComplete="off"
              spellCheck={false}
              translate="no"
              className="h-10 font-mono"
              aria-invalid={errors[`${draft.key}:command`] !== undefined}
              aria-describedby={describedBy("command", `${base}-command-hint`)}
            />
            <p id={`${base}-command-hint`} className="text-sm text-muted-foreground">
              <Trans>One line, up to 1,024 bytes, as typed in the console.</Trans>
            </p>
            {fieldError("command")}
          </div>
        )}
        {draft.action === "delete_files" && (
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${base}-paths`}>
              <Trans>Files and folders to delete</Trans>
            </Label>
            <textarea
              id={`${base}-paths`}
              data-field={`${draft.key}:deleteFiles`}
              rows={3}
              value={draft.deleteFiles}
              onChange={(event) => onChange({ deleteFiles: event.currentTarget.value })}
              spellCheck={false}
              autoComplete="off"
              translate="no"
              className={`${textareaClass} font-mono`}
              aria-invalid={errors[`${draft.key}:deleteFiles`] !== undefined}
              aria-describedby={describedBy("deleteFiles", `${base}-paths-hint`)}
            />
            <div
              id={`${base}-paths-hint`}
              className="flex flex-col gap-1 text-sm text-muted-foreground"
            >
              <p>
                <Trans>
                  One path per line from the server's folder, up to {DELETE_PATHS_MAX}, for example
                  “logs/old.log”. A folder is deleted with everything in it. Patterns such as “*”
                  are not supported.
                </Trans>
              </p>
              <p data-note="delete-files-node">
                <Trans>
                  Not every node can do this yet. If this server's node cannot, the panel refuses to
                  save the schedule.
                </Trans>
              </p>
            </div>
            {fieldError("deleteFiles")}
          </div>
        )}
        {draft.action === "backup" && (
          <div className="flex min-w-0 flex-col gap-2">
            <Label htmlFor={`${base}-ignored`}>
              <Trans>Files to leave out (optional)</Trans>
            </Label>
            <textarea
              id={`${base}-ignored`}
              data-field={`${draft.key}:ignored`}
              rows={3}
              value={draft.ignored}
              onChange={(event) => onChange({ ignored: event.currentTarget.value })}
              spellCheck={false}
              autoComplete="off"
              translate="no"
              className={`${textareaClass} font-mono`}
              aria-invalid={errors[`${draft.key}:ignored`] !== undefined}
              aria-describedby={describedBy("ignored", `${base}-ignored-hint`)}
            />
            <p id={`${base}-ignored-hint`} className="text-sm text-muted-foreground">
              <Trans>
                One pattern per line, like in .gitignore. At the backup limit the oldest unlocked
                backup is deleted.
              </Trans>
            </p>
            {fieldError("ignored")}
          </div>
        )}
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor={`${base}-offset`}>
            <Trans>Wait before this task (seconds)</Trans>
          </Label>
          <Input
            id={`${base}-offset`}
            data-field={`${draft.key}:offset`}
            type="number"
            inputMode="numeric"
            min={0}
            max={OFFSET_MAX}
            step={1}
            value={draft.offset}
            onChange={(event) => onChange({ offset: event.currentTarget.value })}
            autoComplete="off"
            className="h-10 w-32 tabular-nums"
            aria-invalid={errors[`${draft.key}:offset`] !== undefined}
            aria-describedby={describedBy("offset", `${base}-offset-hint`)}
          />
          <p id={`${base}-offset-hint`} className="text-sm text-muted-foreground">
            {index === 0 ? (
              <Trans>0 to 900 seconds after the run starts.</Trans>
            ) : (
              <Trans>0 to 900 seconds after the previous task finished.</Trans>
            )}
          </p>
          {fieldError("offset")}
        </div>
        <Label htmlFor={`${base}-continue`} className="w-fit cursor-pointer leading-snug">
          <input
            id={`${base}-continue`}
            type="checkbox"
            className={checkboxClass}
            checked={draft.continueOnFailure}
            onChange={(event) => onChange({ continueOnFailure: event.currentTarget.checked })}
          />
          <Trans>Continue with the next task if this one fails</Trans>
        </Label>
        {fieldError("sequence")}
        <div className="flex flex-wrap gap-2">
          <Button
            type="button"
            variant="outline"
            data-move="up"
            disabled={index === 0}
            aria-label={t`Move task ${number} up`}
            onClick={() => onMove(-1)}
          >
            <ArrowUpIcon aria-hidden="true" />
            <Trans>Up</Trans>
          </Button>
          <Button
            type="button"
            variant="outline"
            data-move="down"
            disabled={index === count - 1}
            aria-label={t`Move task ${number} down`}
            onClick={() => onMove(1)}
          >
            <ArrowDownIcon aria-hidden="true" />
            <Trans>Down</Trans>
          </Button>
          <Button
            type="button"
            variant="outline"
            aria-label={t`Remove task ${number}`}
            onClick={onRemove}
          >
            <Trash2Icon aria-hidden="true" />
            <Trans>Remove</Trans>
          </Button>
        </div>
      </fieldset>
    </li>
  );
}
