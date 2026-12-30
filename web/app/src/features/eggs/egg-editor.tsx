// The egg editor (AC-35): every field of an EggDefinition, startup commands as
// ordered argv lists (D34) or as one line each in shell mode (D63), field errors
// from 422 pointers. A changed startup mode or installer file system of an egg
// that servers use is confirmed before it is sent.
import type { I18n, MessageDescriptor } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";
import { Trans, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon, CoffeeIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { SaveRow } from "@/components/layout/settings-layout";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Callout } from "@/components/ui/callout";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { type AdminTab, AdminTabs } from "@/features/admin/admin-tabs";
import {
  convertStartup,
  type DraftConfigFile,
  type DraftEdit,
  type DraftImage,
  type DraftProblem,
  type DraftRules,
  type DraftStartup,
  type DraftVariable,
  type EggDraft,
  emptyConfigFile,
  emptyEdit,
  emptyImage,
  emptyRules,
  emptyStartup,
  emptyVariable,
  FEATURES,
  fromDraft,
  keepsArguments,
  losesRuntime,
  MAX_ENUM_VALUES,
  STOP_SIGNALS,
  toDraft,
} from "@/features/eggs/egg-model";
import {
  CheckboxField,
  checkboxClass,
  FieldErrorsContext,
  fieldId,
  NumberField,
  SelectField,
  TextAreaField,
  TextField,
} from "@/features/eggs/form-fields";
import { EGG_GONE } from "@/features/eggs/import-errors";
import { ListField } from "@/features/eggs/list-field";
import { NodeTooOld } from "@/features/eggs/node-too-old";
import {
  isShellMode,
  ShellModeCallout,
  type StartupMode,
  StartupModeChoice,
} from "@/features/eggs/shell-mode";
import { useFocusTarget, useSaveRowInView } from "@/lib/action-focus";
import { ApiError, type EggDefinition } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { problemMessage } from "@/lib/problem-messages";
import { useUnsavedChangesGuard } from "@/lib/unsaved";
import { cn } from "@/lib/utils";

export type SubmitOutcome =
  | { ok: true }
  | { ok: false; fieldErrors?: ReadonlyMap<string, string>; formError?: ReactNode };

/** EggVariable.env_name of the contract. */
const ENV_NAME = /^[A-Z_][A-Z0-9_]{0,63}$/;
const ARGV0 = /^\/startup\/\d+\/argv\/0$/;
const STARTUP_LINE = /^(\/startup\/\d+\/argv)(\/\d+)?$/;
const JAVA_VERSION = /^\/images\/\d+\/java_major$/;
// Examples for the startup hint; kept out of the message text (ICU braces).
const memoryPlaceholder = "{{server.memory_mib}}";
const variablePlaceholder = "{{var.NAME}}";
const javaOptions = "{{JVM_OPTS}}";
const javaRuntime = "jvm";
const heapOption = "-Xmx{{server.heap_mib}}M";
const VARIABLE_NAME = /^\/variables\/\d+\/env_name$/;
/** The panel names the server whose node is too old in front of its reason. */
const REFUSED_SERVER = /^(srv_[0-9a-z]+): /;

/** Maps a failed save to editor field errors (pointers below `prefix`) or a form error. */
export function useEditorErrors() {
  const { t, i18n } = useLingui();

  function fieldText(pointer: string): string {
    if (ARGV0.test(pointer)) {
      return t`Enter a literal program path such as java or /usr/bin/java. Placeholders and shell interpreters (sh, bash, busybox sh, env sh) are refused here.`;
    }
    if (pointer === "/startup_mode") return t`This panel does not accept this startup mode.`;
    if (pointer === "/install/rootfs") return t`This panel does not accept a writable installer.`;
    return t`This value is not accepted. Check the hint and the limits of this field.`;
  }

  function fromError(error: unknown, prefix = "/definition"): SubmitOutcome {
    if (!(error instanceof ApiError)) {
      return {
        ok: false,
        formError: t`The egg could not be saved. Check your connection and try again.`,
      };
    }
    if (error.code === "validation_failed" && error.fieldErrors.length > 0) {
      const fieldErrors = new Map<string, string>();
      for (const fieldError of error.fieldErrors) {
        const inside = fieldError.pointer.startsWith(prefix)
          ? fieldError.pointer.slice(prefix.length)
          : fieldError.pointer;
        fieldErrors.set(inside, fieldText(inside));
      }
      return { ok: false, fieldErrors };
    }
    if (error.code === "not_found") return { ok: false, formError: i18n._(EGG_GONE) };
    const server = REFUSED_SERVER.exec(error.detail ?? "")?.[1];
    if (error.code === "feature_unavailable" && server !== undefined) {
      return { ok: false, formError: <NodeTooOld serverId={server} /> };
    }
    return {
      ok: false,
      formError:
        error.code !== undefined
          ? problemMessage(i18n, error.code)
          : t`The egg could not be saved. Try again.`,
    };
  }

  return { fieldText, fromError };
}

/** The editor's tabs, in order (TASK-0313); `?tab=` picks one on the egg pages. */
export const EGG_EDITOR_TABS = ["general", "startup", "variables", "install", "files"] as const;
export type EggEditorTab = (typeof EGG_EDITOR_TABS)[number];

// Which tab holds a draft key (marks the tab as changed) and a field pointer
// (sends an error link to its tab).
type DraftKey = Exclude<keyof EggDraft, "carried">;
const TAB_OF_KEY: Record<DraftKey, EggEditorTab> = {
  name: "general",
  author: "general",
  description: "general",
  tags: "general",
  features: "general",
  runtime: "startup",
  images: "startup",
  startup_mode: "startup",
  startup: "startup",
  default_port: "startup",
  stopKind: "startup",
  stopSignal: "startup",
  stopCommand: "startup",
  stop_timeout_seconds: "startup",
  startup_timeout_seconds: "startup",
  substrings: "startup",
  regexes: "startup",
  strip_ansi: "startup",
  variables: "variables",
  hasInstall: "install",
  install: "install",
  config_files: "files",
  file_denylist: "files",
};

const TAB_OF_POINTER: readonly [string, EggEditorTab][] = [
  ["/name", "general"],
  ["/author", "general"],
  ["/description", "general"],
  ["/tags", "general"],
  ["/features", "general"],
  ["/images", "startup"],
  ["/default_port", "startup"],
  ["/startup_timeout_seconds", "startup"],
  ["/stop_timeout_seconds", "startup"],
  ["/startup_mode", "startup"],
  ["/startup", "startup"],
  ["/runtime", "startup"],
  ["/stop", "startup"],
  ["/started", "startup"],
  ["/variables", "variables"],
  ["/install", "install"],
  ["/config_files", "files"],
  ["/file_denylist", "files"],
];

/** The tab that shows the field of `pointer`; undefined for a pointer without a field. */
export function tabOfPointer(pointer: string): EggEditorTab | undefined {
  return TAB_OF_POINTER.find(
    ([prefix]) => pointer === prefix || pointer.startsWith(`${prefix}/`),
  )?.[1];
}

const PROBLEM_TEXT: Record<DraftProblem, MessageDescriptor> = {
  line_break: msg`Enter the startup command on one line, without a line break.`,
  jvm_opts: msg`Shell mode does not know ${javaOptions}. Write the Java options yourself, for example ${heapOption}.`,
  required: msg`Enter a whole number.`,
  integer: msg`Enter a whole number without decimals.`,
};

/** What the panel would refuse anyway, said in words before it is sent. */
function draftErrors(
  i18n: I18n,
  draft: EggDraft,
  problems: ReadonlyMap<string, DraftProblem> | undefined,
): Map<string, string> {
  const next = new Map<string, string>();
  if (draft.name.trim() === "") next.set("/name", i18n._(msg`Enter a name.`));
  for (const [index, { value: variable }] of draft.variables.entries()) {
    if (!ENV_NAME.test(variable.env_name)) {
      next.set(
        `/variables/${index}/env_name`,
        i18n._(
          msg`Enter a name of uppercase letters, digits and underscores that does not start with a digit.`,
        ),
      );
    }
    if (variable.name.trim() === "") {
      next.set(`/variables/${index}/name`, i18n._(msg`Enter a display name.`));
    }
  }
  for (const [pointer, problem] of problems ?? []) next.set(pointer, i18n._(PROBLEM_TEXT[problem]));
  return next;
}

/** What a save changes for the servers of the egg, besides its fields. */
interface StartupChange {
  mode?: StartupMode;
  rootfs?: "read_only" | "writable";
  /** The egg gives up the Java runtime, which shell mode excludes, or takes it back. */
  runtime?: "removed" | "restored";
}

function startupChange(before: EggDefinition, after: EggDefinition): StartupChange | undefined {
  const mode = isShellMode(after) ? "shell" : "argv";
  const rootfs = after.install?.rootfs ?? "read_only";
  const modeChanged = mode !== (isShellMode(before) ? "shell" : "argv");
  const rootfsChanged =
    after.install !== null && rootfs !== (before.install?.rootfs ?? "read_only");
  if (!modeChanged && !rootfsChanged) return undefined;
  const had = before.runtime !== undefined;
  const has = after.runtime !== undefined;
  return {
    ...(modeChanged ? { mode } : {}),
    ...(rootfsChanged ? { rootfs } : {}),
    ...(had !== has ? { runtime: has ? "restored" : "removed" } : {}),
  };
}

export function EggEditor({
  initial,
  submitLabel,
  pendingLabel,
  onSubmit,
  initialErrors,
  secondaryAction,
  quietUntilChanged,
  status,
  tab: linkedTab,
  onTab,
  confirmStartupChange,
}: {
  initial: EggDefinition;
  submitLabel: string;
  pendingLabel: string;
  onSubmit: (definition: EggDefinition) => Promise<SubmitOutcome>;
  /** Errors to show from the start, e.g. import issues with a target pointer. */
  initialErrors?: ReadonlyMap<string, string>;
  secondaryAction?: ReactNode;
  /** The submit button turns into the primary action with the first unsaved change. */
  quietUntilChanged?: boolean;
  /** A short status in the save bar, e.g. "Saved as version 3." */
  status?: ReactNode;
  /**
   * The selected tab from the URL (`?tab=`, like the admin server page);
   * without `onTab` (the import page) the editor keeps the tab itself.
   */
  tab?: EggEditorTab | undefined;
  onTab?: ((tab: EggEditorTab) => void) | undefined;
  /** Servers may use this egg: ask before a changed startup mode or installer reaches them. */
  confirmStartupChange?: boolean;
}) {
  const { t, i18n } = useLingui();
  const formId = useId();
  const [draft, setDraft] = useState<EggDraft>(() => toDraft(initial));
  const [allErrors, setErrors] = useState<ReadonlyMap<string, string>>(
    () => initialErrors ?? new Map(),
  );
  const [formError, setFormError] = useState<ReactNode>(undefined);
  const [pending, setPending] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [asked, setAsked] = useState<
    { definition: EggDefinition; change: StartupChange } | undefined
  >(undefined);
  const summaryRef = useRef<HTMLDivElement>(null);
  const saveRef = useRef<HTMLButtonElement>(null);
  const failedRef = useRef(false);
  // After a failed save the errors take the focus, else the save button keeps it.
  const afterConfirm = useFocusTarget(() =>
    failedRef.current ? summaryRef.current : saveRef.current,
  );
  const [focusSummary, setFocusSummary] = useState(0);
  // TASK-0313 (density rules 1, 5 and 11): the sections as tabs, linked by
  // `?tab=` like the admin server page. After a failed save the first tab
  // with an error opens.
  const [ownTab, setOwnTab] = useState<EggEditorTab>(
    () =>
      [...(initialErrors?.keys() ?? [])].map(tabOfPointer).find((owner) => owner !== undefined) ??
      "general",
  );
  const tab = onTab !== undefined ? (linkedTab ?? "general") : ownTab;
  const [changed, setChanged] = useState<ReadonlySet<EggEditorTab>>(() => new Set());
  // An error link asks for a field in another tab: focus it once that tab has rendered.
  const [focusField, setFocusField] = useState<string | undefined>(undefined);

  useEffect(() => {
    if (focusSummary > 0) summaryRef.current?.focus();
  }, [focusSummary]);

  useEffect(() => {
    if (focusField === undefined) return;
    setFocusField(undefined);
    document.getElementById(focusField)?.focus();
  }, [focusField]);

  function selectTab(next: EggEditorTab) {
    if (onTab !== undefined) onTab(next);
    else setOwnTab(next);
  }

  function change<K extends DraftKey>(key: K, value: EggDraft[K]) {
    setDraft((current) => ({ ...current, [key]: value }));
    const owner = TAB_OF_KEY[key];
    setChanged((current) => (current.has(owner) ? current : new Set([...current, owner])));
  }

  function showErrors(next: ReadonlyMap<string, string>) {
    setErrors(next);
    const first = [...next.keys()].map(tabOfPointer).find((owner) => owner !== undefined);
    if (first !== undefined && ![...next.keys()].some((p) => tabOfPointer(p) === tab)) {
      selectTab(first);
    }
  }

  /** Every command is written for the other mode; errors about fields that go away go too. */
  function changeStartupMode(mode: StartupMode | undefined) {
    if ((mode ?? "argv") === (draft.startup_mode ?? "argv")) return;
    setDraft((current) => ({
      ...current,
      startup_mode: mode,
      startup: current.startup.map((item) => ({
        ...item,
        value: convertStartup(item.value, mode ?? "argv"),
      })),
    }));
    setChanged((current) => new Set([...current, "startup"]));
    setErrors(
      (current) =>
        new Map(
          [...current].filter(
            ([pointer]) =>
              pointer !== "/startup_mode" &&
              !STARTUP_LINE.test(pointer) &&
              !JAVA_VERSION.test(pointer),
          ),
        ),
    );
  }

  /** The texts that depend on the startup mode and the installer. */
  function explain(next: ReadonlyMap<string, string>): ReadonlyMap<string, string> {
    const shell = draft.startup_mode === "shell";
    const reserved = shell || (draft.hasInstall && draft.install.rootfs === "writable");
    return new Map(
      [...next].map(([pointer, message]) => {
        if (shell && STARTUP_LINE.test(pointer)) {
          return [pointer, t`This startup line is not accepted. Check its placeholders.`];
        }
        if (reserved && VARIABLE_NAME.test(pointer)) {
          return [
            pointer,
            t`This name is not accepted. Every name may be used once, and shell mode and a writable installer refuse names that the shell uses itself, for example ENV, IFS or BASH_ENV.`,
          ];
        }
        return [pointer, message];
      }),
    );
  }

  /** Resolves to whether the egg was saved; the errors are on the page otherwise. */
  async function save(definition: EggDefinition): Promise<boolean> {
    setPending(true);
    return attempt(
      async () => {
        const outcome = await onSubmit(definition);
        if (outcome.ok) {
          setErrors(new Map());
          setChanged(new Set());
        } else {
          showErrors(explain(outcome.fieldErrors ?? new Map()));
          setFormError(outcome.formError);
        }
        return outcome.ok;
      },
      { onSettled: () => setPending(false) },
    );
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending) return;
    setFormError(undefined);
    const result = fromDraft(draft);
    const next = draftErrors(i18n, draft, result.problems);
    if (result.problems !== undefined || next.size > 0) {
      showErrors(next);
      setFocusSummary((count) => count + 1);
      return;
    }
    const change = confirmStartupChange ? startupChange(initial, result.definition) : undefined;
    if (change !== undefined) {
      setAsked({ definition: result.definition, change });
      failedRef.current = false;
      setConfirming(true);
      return;
    }
    if (!(await save(result.definition))) setFocusSummary((count) => count + 1);
  }

  // In shell mode the one element of argv is the startup line, in a field of its own.
  const errors: ReadonlyMap<string, string> =
    draft.startup_mode === "shell"
      ? new Map(
          [...allErrors].map(([pointer, message]) => [
            pointer.replace(STARTUP_LINE, "$1/0"),
            message,
          ]),
        )
      : allErrors;
  const errorCount = errors.size;
  const tabLabels: Record<EggEditorTab, string> = {
    general: t`General`,
    startup: t`Startup and images`,
    variables: t`Variables`,
    install: t`Install`,
    files: t`Config files`,
  };
  const tabs: AdminTab<EggEditorTab>[] = EGG_EDITOR_TABS.map((id) => {
    const count = [...errors.keys()].filter((pointer) => tabOfPointer(pointer) === id).length;
    return {
      id,
      label:
        count === 0
          ? tabLabels[id]
          : count === 1
            ? t`${tabLabels[id]} (1 error)`
            : t`${tabLabels[id]} (${count} errors)`,
      dirtyLabel: changed.has(id) ? t`(unsaved)` : undefined,
    };
  });
  const dirty = changed.size > 0;
  // Leaving with unsaved changes asks first, like every other form (rule 11).
  useSaveRowInView(dirty);
  useUnsavedChangesGuard(dirty && !pending, { keepOnSamePage: true });

  return (
    <FieldErrorsContext value={{ formId, errors }}>
      <form noValidate onSubmit={(event) => void handleSubmit(event)} className="flex flex-col">
        <div
          ref={summaryRef}
          tabIndex={-1}
          className="flex flex-col gap-3 outline-none not-empty:mb-5"
        >
          {formError !== undefined && (
            <Alert variant="destructive">
              <CircleAlertIcon aria-hidden="true" />
              <AlertDescription>{formError}</AlertDescription>
            </Alert>
          )}
          {errorCount > 0 && (
            <ErrorSummary
              formId={formId}
              errors={errors}
              onOpen={(pointer) => {
                const owner = tabOfPointer(pointer);
                if (owner === undefined) return false;
                if (owner !== tab) selectTab(owner);
                setFocusField(fieldId(formId, pointer));
                return true;
              }}
            />
          )}
        </div>

        <AdminTabs label={t`Egg sections`} tabs={tabs} active={tab} onSelect={selectTab}>
          {(id) => (
            <EditorTab
              id={id}
              draft={draft}
              change={change}
              onStartupMode={changeStartupMode}
              savedMode={isShellMode(initial) ? "shell" : "argv"}
            />
          )}
        </AdminTabs>

        {/* One save bar for every tab. With unsaved changes it sticks to the
            bottom of the viewport and says so (like the admin server page). */}
        <SaveRow dirty={dirty} status={status} className="mt-6">
          <Button
            ref={saveRef}
            type="submit"
            // An existing egg: saving leads only while there is something to save.
            variant={quietUntilChanged && !dirty && !pending ? "outline" : "default"}
            aria-busy={pending}
            aria-disabled={pending}
          >
            {pending ? pendingLabel : submitLabel}
          </Button>
          {secondaryAction}
        </SaveRow>
      </form>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        finalFocus={afterConfirm}
        size="md"
        title={
          asked?.change.mode === undefined
            ? t`Change the installer of this egg?`
            : t`Change how this egg starts?`
        }
        description={asked !== undefined && <StartupChangeText change={asked.change} />}
        confirmLabel={submitLabel}
        pendingLabel={pendingLabel}
        onConfirm={async () => {
          if (asked !== undefined) failedRef.current = !(await save(asked.definition));
          return undefined;
        }}
      />
    </FieldErrorsContext>
  );
}

/** What the confirmation says before the servers of the egg get the change. */
function StartupChangeText({ change }: { change: StartupChange }) {
  return (
    <ul className="flex list-disc flex-col gap-1.5 ps-4">
      {change.mode === "shell" && (
        <li>
          <Trans>
            All servers of this egg run the startup line in shell mode from their next start on.
          </Trans>
        </li>
      )}
      {change.mode === "argv" && (
        <li>
          <Trans>
            All servers of this egg start the program with its list of arguments, without a shell,
            from their next start on.
          </Trans>
        </li>
      )}
      {change.runtime === "removed" && (
        <li>
          <Trans>
            The runtime <code translate="no">{javaRuntime}</code> and the Java versions of the
            images are removed from the saved egg. Halvo no longer sets the Java options of these
            servers.
          </Trans>
        </li>
      )}
      {change.runtime === "restored" && (
        <li>
          <Trans>
            The runtime <code translate="no">{javaRuntime}</code> and the Java versions of the
            images are saved again. Halvo sets the Java options of these servers.
          </Trans>
        </li>
      )}
      {change.rootfs === "writable" && (
        <li>
          <Trans>
            From the next installation on, the install script of all servers of this egg may write
            to its whole container.
          </Trans>
        </li>
      )}
      {change.rootfs === "read_only" && (
        <li>
          <Trans>
            The container of the install script has a read-only file system again from the next
            installation on; only the server directory stays writable.
          </Trans>
        </li>
      )}
      {(change.mode === "shell" || change.rootfs === "writable") && (
        <li>
          <Trans>
            A node with an older daemon cannot start these servers. If one of them is on such a
            node, the panel saves nothing and names the server.
          </Trans>
        </li>
      )}
    </ul>
  );
}

function EditorTab({
  id,
  draft,
  change,
  onStartupMode,
  savedMode,
}: {
  id: EggEditorTab;
  draft: EggDraft;
  change: Change;
} & StartupModeProps) {
  const { t } = useLingui();
  switch (id) {
    case "general":
      return <GeneralSection draft={draft} change={change} />;
    case "startup":
      // Images beside stop and start detection from 1280 px (density rule 3); the
      // startup commands take the whole row, their arguments are long.
      return (
        <div className="card-row grid min-w-0 gap-5 xl:grid-cols-2">
          <ImagesSection draft={draft} change={change} />
          <StopSection draft={draft} change={change} />
          <div className="min-w-0 xl:col-span-full">
            <StartupSection
              draft={draft}
              change={change}
              onStartupMode={onStartupMode}
              savedMode={savedMode}
            />
          </div>
        </div>
      );
    case "variables":
      return <VariablesSection draft={draft} change={change} />;
    case "install":
      return <InstallSection draft={draft} change={change} />;
    case "files":
      return (
        <div className="flex min-w-0 flex-col gap-5">
          <ConfigFilesSection draft={draft} change={change} />
          <Section title={t`Protected files`}>
            <ListField
              legend={t`File denylist`}
              description={
                <Trans>
                  Users of a server cannot open, change or delete these files in the file manager or
                  over SFTP; admins who may manage server files can, but only in the file manager.
                </Trans>
              }
              pointer="/file_denylist"
              items={draft.file_denylist}
              onChange={(items) => change("file_denylist", items)}
              create={() => ""}
              itemName={(n) => t`denylist entry ${n}`}
              addLabel={t`Add denylist entry`}
              max={128}
              renderItem={(item, index, update) => (
                <TextField
                  pointer={`/file_denylist/${index}`}
                  label={t`Path pattern ${index + 1}`}
                  value={item.value}
                  onChange={update}
                  mono
                  maxLength={255}
                />
              )}
            />
          </Section>
        </div>
      );
  }
}

function ErrorSummary({
  formId,
  errors,
  onOpen,
}: {
  formId: string;
  errors: ReadonlyMap<string, string>;
  /** Opens the tab of `pointer` and focuses its field; false when no field shows it. */
  onOpen: (pointer: string) => boolean;
}) {
  const { t } = useLingui();
  const count = errors.size;
  // The common fields by their label; a deeper one keeps the panel's pointer.
  function fieldName(pointer: string): string | undefined {
    if (pointer === "/name") return t`Name`;
    if (pointer === "/author") return t`Author`;
    if (pointer === "/description") return t`Description`;
    if (pointer === "/startup_mode") return t`How the startup command runs`;
    if (pointer === "/install/rootfs") return t`File system of the installer`;
    const variable = /^\/variables\/(\d+)\/(env_name|name|default)$/.exec(pointer);
    if (variable === null) return undefined;
    const n = Number(variable[1]) + 1;
    if (variable[2] === "env_name") return t`Variable ${n}: environment name`;
    return variable[2] === "name"
      ? t`Variable ${n}: display name`
      : t`Variable ${n}: default value`;
  }
  return (
    <Alert variant="destructive">
      <CircleAlertIcon aria-hidden="true" />
      <AlertTitle>
        {t`${plural(count, { one: "# field needs attention", other: "# fields need attention" })}`}
      </AlertTitle>
      <AlertDescription>
        <ul className="flex flex-col gap-1">
          {[...errors].map(([pointer, message]) => (
            <li key={pointer} className="break-words">
              <a
                href={`#${fieldId(formId, pointer)}`}
                onClick={(event) => {
                  // The field may sit in a closed tab: open it, then focus.
                  if (onOpen(pointer)) event.preventDefault();
                }}
                className="underline underline-offset-3"
              >
                {fieldName(pointer) ?? (
                  <code className="text-xs break-all">{pointer === "" ? "/" : pointer}</code>
                )}
              </a>{" "}
              {message}
            </li>
          ))}
        </ul>
      </AlertDescription>
    </Alert>
  );
}

type Change = <K extends DraftKey>(key: K, value: EggDraft[K]) => void;

interface StartupModeProps {
  onStartupMode: (mode: StartupMode | undefined) => void;
  /** The mode the egg came with. */
  savedMode: StartupMode;
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  return (
    <Card role="region" aria-labelledby={id}>
      <CardHeader>
        <CardTitle>
          <h2 id={id} className="text-section break-words">
            {title}
          </h2>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-5">{children}</CardContent>
    </Card>
  );
}

function GeneralSection({ draft, change }: { draft: EggDraft; change: Change }) {
  const { t } = useLingui();
  const featureLabels: Record<(typeof FEATURES)[number], string> = {
    eula: t`EULA`,
    java_version: t`Java version`,
    gsl_token: t`GSL token`,
    pid_limit: t`Process limit`,
    steam_disk_space: t`Steam disk space`,
    hytale_oauth: t`Hytale sign-in`,
  };
  const features = [...FEATURES, ...draft.carried.features];
  return (
    <Section title={t`General`}>
      {/* TASK-0313 (density rule 3): identity on the left, tags and features
          on the right from 1280 px. */}
      <div className="grid min-w-0 gap-5 xl:grid-cols-2 xl:items-start">
        <div className="flex min-w-0 flex-col gap-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <TextField
              pointer="/name"
              label={t`Name`}
              value={draft.name}
              onChange={(value) => change("name", value)}
              maxLength={64}
              hint={<Trans>1 to 64 characters.</Trans>}
            />
            <TextField
              pointer="/author"
              label={t`Author`}
              value={draft.author}
              onChange={(value) => change("author", value)}
            />
          </div>
          <TextAreaField
            pointer="/description"
            label={t`Description`}
            value={draft.description}
            onChange={(value) => change("description", value)}
            hint={<Trans>Plain text, at most 4096 bytes.</Trans>}
          />
        </div>
        <div className="flex min-w-0 flex-col gap-4">
          <ListField
            legend={t`Tags`}
            description={<Trans>Lowercase letters, digits and hyphens.</Trans>}
            pointer="/tags"
            items={draft.tags}
            onChange={(items) => change("tags", items)}
            create={() => ""}
            itemName={(n) => t`tag ${n}`}
            addLabel={t`Add tag`}
            max={16}
            renderItem={(item, index, update) => (
              <TextField
                pointer={`/tags/${index}`}
                label={t`Tag ${index + 1}`}
                value={item.value}
                onChange={update}
                maxLength={32}
              />
            )}
          />
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-2 text-sm leading-none font-medium">
              <Trans>Features</Trans>
            </legend>
            <p className="text-sm text-muted-foreground">
              <Trans>The console offers the matching dialog when it is needed.</Trans>
            </p>
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              {features.map((feature, index) => (
                <CheckboxField
                  key={feature}
                  pointer={`/features/${index}`}
                  label={featureLabels[feature]}
                  checked={draft.features.includes(feature)}
                  onChange={(checked) =>
                    change(
                      "features",
                      checked
                        ? features.filter((f) => f === feature || draft.features.includes(f))
                        : draft.features.filter((f) => f !== feature),
                    )
                  }
                />
              ))}
            </div>
          </fieldset>
        </div>
      </div>
    </Section>
  );
}

function ImagesSection({ draft, change }: { draft: EggDraft; change: Change }) {
  const { t } = useLingui();
  return (
    <Section title={t`Images`}>
      <ListField<DraftImage>
        legend={t`Container images`}
        description={<Trans>A server uses one image; the first one is the default.</Trans>}
        pointer="/images"
        layout="block"
        items={draft.images}
        onChange={(items) => change("images", items)}
        create={emptyImage}
        itemName={(n) => t`image ${n}`}
        itemTitle={(item) => item.value.label}
        hideLegend
        addLabel={t`Add image`}
        min={1}
        max={16}
        renderItem={(item, index, update) => (
          <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
            <TextField
              pointer={`/images/${index}/label`}
              label={t`Label`}
              value={item.value.label}
              onChange={(label) => update({ ...item.value, label })}
              maxLength={64}
            />
            <TextField
              pointer={`/images/${index}/ref`}
              label={t`Image reference`}
              value={item.value.ref}
              onChange={(ref) => update({ ...item.value, ref })}
              mono
              placeholder="ghcr.io/pterodactyl/yolks:java_21"
              hint={<Trans>With a tag or a digest. The node must allow the image.</Trans>}
            />
            {/* The Java runtime needs the major version of every image. */}
            {!losesRuntime(draft) && (draft.runtime === "jvm" || item.value.java_major !== "") && (
              <NumberField
                pointer={`/images/${index}/java_major`}
                label={t`Java version`}
                value={item.value.java_major}
                onChange={(java_major) => update({ ...item.value, java_major })}
                hint={<Trans>The major version in this image, for example 21.</Trans>}
              />
            )}
          </div>
        )}
      />
    </Section>
  );
}

function StartupSection({
  draft,
  change,
  onStartupMode,
  savedMode,
}: {
  draft: EggDraft;
  change: Change;
} & StartupModeProps) {
  const { t } = useLingui();
  const shell = draft.startup_mode === "shell";
  return (
    <Section title={t`Startup`}>
      <NumberField
        pointer="/default_port"
        label={t`Default port`}
        value={draft.default_port}
        onChange={(value) => change("default_port", value)}
        hint={<Trans>The port the game binds inside the container, 1024 to 65535.</Trans>}
        className="sm:max-w-xs"
      />
      <StartupModeChoice
        mode={draft.startup_mode}
        keepsArguments={keepsArguments(draft)}
        onChange={onStartupMode}
      />
      {shell && <ShellModeCallout context={savedMode === "shell" ? "egg" : "draft"} />}
      {/* Once shell mode is saved, the egg has no runtime left to lose. */}
      {losesRuntime(draft) && savedMode !== "shell" && (
        <Callout
          variant="warning"
          data-loses-runtime=""
          icon={<CoffeeIcon aria-hidden="true" />}
          title={<Trans>Halvo no longer sets the Java options of this egg</Trans>}
          description={
            <Trans>
              Replace <code translate="no">{javaOptions}</code> in the startup line by your own
              options, for example <code translate="no">{heapOption}</code>. The Java versions of
              the images are left out of the egg when you save.
            </Trans>
          }
        />
      )}
      <ListField<DraftStartup>
        legend={t`Startup commands`}
        description={
          shell ? (
            <Trans>
              Each command is one line that the start script of the image runs in the container.
              Placeholders such as <code>{variablePlaceholder}</code> stay in the line; the script
              takes the values from the environment.
            </Trans>
          ) : (
            <Trans>
              Each command is a list of arguments without a shell. Placeholders such as{" "}
              <code>{memoryPlaceholder}</code> or <code>{variablePlaceholder}</code> become exactly
              one argument each.
            </Trans>
          )
        }
        pointer="/startup"
        layout="block"
        items={draft.startup}
        onChange={(items) => change("startup", items)}
        create={() => emptyStartup()}
        itemName={(n) => t`startup command ${n}`}
        itemTitle={(item) => item.value.label}
        addLabel={t`Add startup command`}
        min={1}
        max={16}
        renderItem={(item, index, update) => (
          <div className="flex flex-col gap-4">
            <TextField
              pointer={`/startup/${index}/label`}
              label={t`Label`}
              value={item.value.label}
              onChange={(label) => update({ ...item.value, label })}
              maxLength={64}
              className="max-w-md"
            />
            {shell ? (
              <TextAreaField
                pointer={`/startup/${index}/argv/0`}
                label={t`Startup line`}
                value={item.value.line}
                onChange={(line) => update({ ...item.value, line })}
                mono
                wrap
                rows={3}
              />
            ) : (
              <ListField
                legend={t`Arguments`}
                pointer={`/startup/${index}/argv`}
                items={item.value.argv}
                onChange={(argv) => update({ ...item.value, argv })}
                create={() => ""}
                itemName={(n) => t`argument ${n}`}
                addLabel={t`Add argument`}
                min={1}
                max={64}
                renderItem={(arg, argIndex, updateArg) => (
                  <TextField
                    pointer={`/startup/${index}/argv/${argIndex}`}
                    label={argIndex === 0 ? t`Program` : t`Argument ${argIndex + 1}`}
                    value={arg.value}
                    onChange={updateArg}
                    mono
                    {...(argIndex === 0
                      ? {
                          hint: (
                            <Trans>
                              A literal program path such as java or ./bedrock_server. Placeholders
                              and shell interpreters are refused here.
                            </Trans>
                          ),
                        }
                      : {})}
                  />
                )}
              />
            )}
          </div>
        )}
      />
    </Section>
  );
}

function StopSection({ draft, change }: { draft: EggDraft; change: Change }) {
  const { t } = useLingui();
  const id = useId();
  return (
    <Section title={t`Stop and start detection`}>
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-2 text-sm leading-none font-medium">
          <Trans>How the server is stopped</Trans>
        </legend>
        <div className="flex flex-wrap gap-x-6 gap-y-2">
          {(draft.carried.nativeStop
            ? (["signal", "command", "native"] as const)
            : (["signal", "command"] as const)
          ).map((kind) => (
            <div key={kind} className="flex items-center gap-2">
              <input
                id={`${id}-${kind}`}
                type="radio"
                name={`${id}-stop-kind`}
                value={kind}
                checked={draft.stopKind === kind}
                onChange={() => change("stopKind", kind)}
                className={checkboxClass}
              />
              <label htmlFor={`${id}-${kind}`} className="text-sm">
                {kind === "signal"
                  ? t`Send a signal`
                  : kind === "command"
                    ? t`Send a console command`
                    : t`Use the stop signal of the image`}
              </label>
            </div>
          ))}
        </div>
      </fieldset>
      <div className="grid gap-4 sm:grid-cols-2">
        {draft.stopKind === "signal" && (
          <SelectField
            pointer="/stop/signal"
            label={t`Signal`}
            value={draft.stopSignal}
            onChange={(value) => change("stopSignal", value)}
            options={[...STOP_SIGNALS, ...draft.carried.signals].map((signal) => ({
              value: signal,
              label: signal,
            }))}
          />
        )}
        {draft.stopKind === "command" && (
          <TextField
            pointer="/stop/command"
            label={t`Stop command`}
            value={draft.stopCommand}
            onChange={(value) => change("stopCommand", value)}
            mono
            maxLength={2048}
            hint={<Trans>One console line, for example stop or end.</Trans>}
          />
        )}
        <NumberField
          pointer="/stop_timeout_seconds"
          label={t`Stop timeout (seconds)`}
          value={draft.stop_timeout_seconds}
          onChange={(value) => change("stop_timeout_seconds", value)}
          hint={<Trans>1 to 600; the server is killed after it.</Trans>}
        />
      </div>
      <ListField
        legend={t`Started when the output contains`}
        description={<Trans>At least one text or regular expression in total.</Trans>}
        pointer="/started/substrings"
        items={draft.substrings}
        onChange={(items) => change("substrings", items)}
        create={() => ""}
        itemName={(n) => t`started text ${n}`}
        addLabel={t`Add text`}
        max={8}
        renderItem={(item, index, update) => (
          <TextField
            pointer={`/started/substrings/${index}`}
            label={t`Text ${index + 1}`}
            value={item.value}
            onChange={update}
            mono
          />
        )}
      />
      <ListField
        legend={t`Started when the output matches`}
        description={<Trans>RE2 regular expressions.</Trans>}
        pointer="/started/regexes"
        items={draft.regexes}
        onChange={(items) => change("regexes", items)}
        create={() => ""}
        itemName={(n) => t`started expression ${n}`}
        addLabel={t`Add regular expression`}
        max={8}
        renderItem={(item, index, update) => (
          <TextField
            pointer={`/started/regexes/${index}`}
            label={t`Expression ${index + 1}`}
            value={item.value}
            onChange={update}
            mono
          />
        )}
      />
      <div className="grid gap-4 sm:grid-cols-2">
        <CheckboxField
          pointer="/started/strip_ansi"
          label={t`Remove colour codes before matching`}
          checked={draft.strip_ansi}
          onChange={(value) => change("strip_ansi", value)}
          className="sm:pt-8"
        />
        <NumberField
          pointer="/startup_timeout_seconds"
          label={t`Startup timeout (seconds)`}
          value={draft.startup_timeout_seconds}
          onChange={(value) => change("startup_timeout_seconds", value)}
          hint={<Trans>1 to 600.</Trans>}
        />
      </div>
    </Section>
  );
}

function ConfigFilesSection({ draft, change }: { draft: EggDraft; change: Change }) {
  const { t } = useLingui();
  return (
    <Section title={t`Config files`}>
      <ListField<DraftConfigFile>
        legend={t`Files patched before every start`}
        pointer="/config_files"
        layout="block"
        items={draft.config_files}
        onChange={(items) => change("config_files", items)}
        create={emptyConfigFile}
        itemName={(n) => t`config file ${n}`}
        itemTitle={(item) => item.value.path}
        addLabel={t`Add config file`}
        max={32}
        renderItem={(item, index, update) => {
          const file = item.value;
          const base = `/config_files/${index}`;
          return (
            <div className="flex flex-col gap-4">
              <div className="grid gap-4 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
                <TextField
                  pointer={`${base}/path`}
                  label={t`Path`}
                  value={file.path}
                  onChange={(path) => update({ ...file, path })}
                  mono
                  maxLength={255}
                  hint={
                    file.path_template === true ? (
                      <Trans>Relative to the server directory; may contain placeholders.</Trans>
                    ) : (
                      <Trans>Relative to the server directory; no placeholders.</Trans>
                    )
                  }
                />
                <SelectField
                  pointer={`${base}/parser`}
                  label={t`Parser`}
                  value={file.parser}
                  onChange={(parser) => update({ ...file, parser })}
                  options={[
                    { value: "properties", label: "properties" },
                    { value: "file", label: t`file (line prefix)` },
                    { value: "json", label: "json" },
                    { value: "yaml", label: "yaml" },
                    { value: "ini", label: "ini" },
                    { value: "xml", label: "xml" },
                    { value: "toml", label: "toml" },
                  ]}
                />
              </div>
              <CheckboxField
                pointer={`${base}/create`}
                label={t`Create the file if it is missing`}
                checked={file.create}
                onChange={(create) => update({ ...file, create })}
              />
              {file.path_template !== undefined && (
                <CheckboxField
                  pointer={`${base}/path_template`}
                  label={t`Replace placeholders in the path`}
                  checked={file.path_template}
                  onChange={(path_template) => update({ ...file, path_template })}
                />
              )}
              <ListField<DraftEdit>
                legend={t`Edits`}
                pointer={`${base}/edits`}
                layout="block"
                items={file.edits}
                onChange={(edits) => update({ ...file, edits })}
                create={emptyEdit}
                itemName={(n) => t`edit ${n}`}
                itemTitle={(item) => item.value.key}
                framed
                addLabel={t`Add edit`}
                min={1}
                max={128}
                renderItem={(edit, editIndex, updateEdit) => {
                  const e = edit.value;
                  const editBase = `${base}/edits/${editIndex}`;
                  return (
                    <div className="flex flex-col gap-4">
                      <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,10rem)]">
                        <TextField
                          pointer={`${editBase}/key`}
                          label={t`Key`}
                          value={e.key}
                          onChange={(key) => updateEdit({ ...e, key })}
                          mono
                          hint={
                            file.parser === "json" || file.parser === "yaml" ? (
                              <Trans>A dot path, for example settings.port.</Trans>
                            ) : undefined
                          }
                        />
                        <TextField
                          pointer={`${editBase}/value`}
                          label={t`Value`}
                          value={e.value}
                          onChange={(value) => updateEdit({ ...e, value })}
                          mono
                          hint={<Trans>May contain placeholders.</Trans>}
                        />
                        <SelectField
                          pointer={`${editBase}/type`}
                          label={t`Value type`}
                          value={e.type}
                          onChange={(type) => updateEdit({ ...e, type })}
                          options={[
                            { value: "auto", label: t`Automatic` },
                            { value: "string", label: t`Text` },
                            { value: "integer", label: t`Whole number` },
                            { value: "boolean", label: t`Boolean` },
                          ]}
                        />
                      </div>
                      {e.condition === "matches" || e.when_current_matches !== "" ? (
                        <SelectField
                          pointer={`${editBase}/condition`}
                          label={t`When the edit applies`}
                          value={e.condition}
                          onChange={(condition) => updateEdit({ ...e, condition })}
                          options={[
                            { value: "always", label: t`Always` },
                            { value: "equals", label: t`Only when the current value equals` },
                            { value: "matches", label: t`Only when the current value matches` },
                          ]}
                          className="sm:max-w-md"
                        />
                      ) : (
                        <CheckboxField
                          pointer={`${editBase}/conditional`}
                          label={t`Only when the current value equals`}
                          checked={e.condition === "equals"}
                          onChange={(on) =>
                            updateEdit({ ...e, condition: on ? "equals" : "always" })
                          }
                        />
                      )}
                      {e.condition === "matches" && (
                        <TextField
                          pointer={`${editBase}/when_current_matches`}
                          label={t`Pattern of the current value`}
                          value={e.when_current_matches}
                          onChange={(when_current_matches) =>
                            updateEdit({ ...e, when_current_matches })
                          }
                          mono
                          hint={
                            <Trans>
                              An RE2 regular expression. The value above replaces every match; $1
                              stands for the first group.
                            </Trans>
                          }
                        />
                      )}
                      {e.condition === "equals" && (
                        <TextField
                          pointer={`${editBase}/when_current_equals`}
                          label={t`Current value`}
                          value={e.when_current_equals}
                          onChange={(when_current_equals) =>
                            updateEdit({ ...e, when_current_equals })
                          }
                          mono
                        />
                      )}
                    </div>
                  );
                }}
              />
            </div>
          );
        }}
      />
    </Section>
  );
}

function InstallSection({ draft, change }: { draft: EggDraft; change: Change }) {
  const { t } = useLingui();
  const install = draft.install;
  return (
    <Section title={t`Install`}>
      <CheckboxField
        pointer="/install"
        label={t`Run an install script when a server is created`}
        checked={draft.hasInstall}
        onChange={(value) => change("hasInstall", value)}
      />
      {draft.hasInstall && (
        <>
          <div className="grid gap-4 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_minmax(0,1fr)]">
            <TextField
              pointer="/install/image"
              label={t`Installer image`}
              value={install.image}
              onChange={(image) => change("install", { ...install, image })}
              mono
            />
            <SelectField
              pointer="/install/shell"
              label={t`Shell`}
              value={install.shell}
              onChange={(shell) => change("install", { ...install, shell })}
              options={[
                { value: "bash", label: "bash" },
                { value: "ash", label: "ash" },
                { value: "sh", label: "sh" },
              ]}
            />
            <NumberField
              pointer="/install/timeout_seconds"
              label={t`Timeout (seconds)`}
              value={install.timeout_seconds}
              onChange={(timeout_seconds) => change("install", { ...install, timeout_seconds })}
              hint={<Trans>60 to 3600.</Trans>}
            />
          </div>
          <SelectField
            pointer="/install/rootfs"
            label={t`File system of the installer`}
            value={install.rootfs ?? "read_only"}
            // Read-only is the default and is written as an absent field.
            onChange={(rootfs) =>
              change("install", {
                ...install,
                rootfs: rootfs === "writable" ? "writable" : undefined,
              })
            }
            options={[
              { value: "read_only", label: t`Read-only` },
              { value: "writable", label: t`Writable` },
            ]}
            hint={
              <Trans>
                Writable lets the script install packages in its own container. Only the files in
                /mnt/server are kept.
              </Trans>
            }
            className="sm:max-w-md"
          />
          <TextAreaField
            pointer="/install/script"
            label={t`Install script`}
            value={install.script}
            onChange={(script) => change("install", { ...install, script })}
            mono
            rows={14}
            hint={
              <Trans>
                Runs as root in the installer container with the server directory at /mnt/server.
                The script is never templated; variables are available as environment variables.
              </Trans>
            }
          />
        </>
      )}
    </Section>
  );
}

function VariablesSection({ draft, change }: { draft: EggDraft; change: Change }) {
  const { t } = useLingui();
  return (
    <Section title={t`Variables`}>
      <ListField<DraftVariable>
        legend={t`Environment variables`}
        pointer="/variables"
        layout="block"
        items={draft.variables}
        onChange={(items) => change("variables", items)}
        create={emptyVariable}
        itemName={(n) => t`variable ${n}`}
        itemTitle={(item) => item.value.env_name}
        hideLegend
        addLabel={t`Add variable`}
        max={64}
        renderItem={(item, index, update) => (
          <VariableEditor variable={item.value} base={`/variables/${index}`} onChange={update} />
        )}
      />
    </Section>
  );
}

function VariableEditor({
  variable,
  base,
  onChange,
}: {
  variable: DraftVariable;
  base: string;
  onChange: (variable: DraftVariable) => void;
}) {
  const { t } = useLingui();
  const rules = variable.rules;
  const setRules = (next: DraftRules) => onChange({ ...variable, rules: next });
  const r = `${base}/rules`;
  return (
    // One grid for the whole variable: two columns, four from 1280 px, where the
    // description stands beside the type and its limits.
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
      <TextField
        pointer={`${base}/env_name`}
        label={t`Environment name`}
        value={variable.env_name}
        onChange={(env_name) => onChange({ ...variable, env_name })}
        mono
        maxLength={64}
        hint={<Trans>Uppercase letters, digits and underscores.</Trans>}
        placeholder="SERVER_JARFILE"
      />
      <TextField
        pointer={`${base}/name`}
        label={t`Display name`}
        value={variable.name}
        onChange={(name) => onChange({ ...variable, name })}
        maxLength={64}
      />
      <TextField
        pointer={`${base}/default`}
        label={t`Default value`}
        value={variable.default}
        onChange={(value) => onChange({ ...variable, default: value })}
        mono
      />
      <SelectField
        pointer={`${base}/user_access`}
        label={t`Server owner access`}
        value={variable.user_access}
        onChange={(user_access) => onChange({ ...variable, user_access })}
        options={[
          { value: "write", label: t`Can change` },
          { value: "read", label: t`Can see` },
          { value: "hidden", label: t`Hidden (admins only)` },
        ]}
        hint={
          variable.user_access === "hidden" ? (
            <Trans>Hidden from owners, but visible to code running in the server.</Trans>
          ) : undefined
        }
      />
      <TextAreaField
        pointer={`${base}/description`}
        label={t`Description`}
        value={variable.description}
        onChange={(description) => onChange({ ...variable, description })}
        rows={2}
        // It fills the height of the rules beside it, but not that of a list of values.
        className={cn("sm:col-span-2 xl:row-span-2", rules.type === "enum" && "self-start")}
      />
      <SelectField
        pointer={`${r}/type`}
        label={t`Value type`}
        value={rules.type}
        onChange={(type) => setRules({ ...emptyRules(type), required: rules.required })}
        options={[
          { value: "string", label: t`Text` },
          { value: "integer", label: t`Whole number` },
          { value: "boolean", label: t`Switch (two values)` },
          { value: "enum", label: t`Choice from a list` },
        ]}
        hint={<Trans>Changing the type resets its rules.</Trans>}
      />
      <CheckboxField
        pointer={`${r}/required`}
        label={t`A value is required`}
        checked={rules.required}
        onChange={(required) => setRules({ ...rules, required })}
        className="sm:pt-8"
      />
      {rules.type === "string" && (
        <>
          <NumberField
            pointer={`${r}/min_length`}
            label={t`Minimum length`}
            value={rules.min_length}
            onChange={(min_length) => setRules({ ...rules, min_length })}
            hint={<Trans>Empty for no limit.</Trans>}
          />
          <NumberField
            pointer={`${r}/max_length`}
            label={t`Maximum length`}
            value={rules.max_length}
            onChange={(max_length) => setRules({ ...rules, max_length })}
            hint={<Trans>Empty for no limit.</Trans>}
          />
          <div className="col-span-full min-w-0">
            <ListField
              legend={t`Patterns`}
              description={<Trans>RE2 regular expressions, matched anywhere in the value.</Trans>}
              pointer={`${r}/patterns`}
              items={rules.patterns}
              onChange={(patterns) => setRules({ ...rules, patterns })}
              create={() => ""}
              itemName={(n) => t`pattern ${n}`}
              addLabel={t`Add pattern`}
              max={4}
              renderItem={(item, index, update) => (
                <TextField
                  pointer={`${r}/patterns/${index}`}
                  label={t`Pattern ${index + 1}`}
                  value={item.value}
                  onChange={update}
                  mono
                />
              )}
            />
          </div>
        </>
      )}
      {rules.type === "integer" && (
        <>
          <NumberField
            pointer={`${r}/minimum`}
            label={t`Minimum`}
            value={rules.minimum}
            onChange={(minimum) => setRules({ ...rules, minimum })}
            hint={<Trans>Empty for no limit.</Trans>}
          />
          <NumberField
            pointer={`${r}/maximum`}
            label={t`Maximum`}
            value={rules.maximum}
            onChange={(maximum) => setRules({ ...rules, maximum })}
            hint={<Trans>Empty for no limit.</Trans>}
          />
        </>
      )}
      {rules.type === "boolean" && (
        <>
          <TextField
            pointer={`${r}/true_value`}
            label={t`Value when on`}
            value={rules.true_value}
            onChange={(true_value) => setRules({ ...rules, true_value })}
            mono
            maxLength={16}
            hint={<Trans>For example 1 or true.</Trans>}
          />
          <TextField
            pointer={`${r}/false_value`}
            label={t`Value when off`}
            value={rules.false_value}
            onChange={(false_value) => setRules({ ...rules, false_value })}
            mono
            maxLength={16}
            hint={<Trans>For example 0 or false.</Trans>}
          />
        </>
      )}
      {rules.type === "enum" && (
        <div className="min-w-0 sm:col-span-2">
          <ListField
            legend={t`Allowed values`}
            pointer={`${r}/values`}
            items={rules.values}
            onChange={(values) => setRules({ ...rules, values })}
            create={() => ""}
            itemName={(n) => t`allowed value ${n}`}
            addLabel={t`Add allowed value`}
            max={MAX_ENUM_VALUES}
            renderItem={(item, index, update) => (
              <TextField
                pointer={`${r}/values/${index}`}
                label={t`Value ${index + 1}`}
                value={item.value}
                onChange={update}
                mono
              />
            )}
          />
        </div>
      )}
    </div>
  );
}

/** A read-only note for admins who may see but not change eggs. */
export function ReadOnlyNote({ className }: { className?: string }) {
  return (
    <p className={cn("text-sm text-muted-foreground", className)}>
      <Trans>You can see this egg but not change it.</Trans>
    </p>
  );
}
