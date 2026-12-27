// TASK-0596 AC-01: one group of the daemon settings as a form of its own. The
// inputs show what the panel has configured; an edit is kept beside it, so a
// refresh of the state (every 2 s while the node applies a change) never drops
// what the person is typing. Only edited fields are sent. A field the operator
// set on the node is shown with that value and cannot be changed here.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { LockIcon } from "lucide-react";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { SettingsToggle } from "@/components/layout/settings-layout";
import { Input } from "@/components/ui/input";
import { matchesZone, zoneList, zoneSearchText } from "@/features/account/timezone-combobox";
import { Mono } from "@/features/admin/admin-ui";
import { SudoCancelled, useSudo } from "@/features/auth/sudo";
import { selectClass, textareaClass } from "@/features/eggs/form-fields";
import {
  DAEMON_GROUPS,
  DAEMON_LIMITS,
  type DaemonField,
  type DaemonGroup,
  type DaemonUpdate,
  type DaemonValues,
  draftInForce,
  draftOf,
  type FieldDraft,
  isNumberField,
  LISTEN_DEFAULT,
  listenPort,
  parseDraft,
  rowOf,
  SEARCH_SKIP_DEFAULT,
  SFTP_LISTEN_DEFAULT,
  sameDraft,
  sharedPort,
  shownValue,
} from "@/features/nodes/node-daemon-model";
import { useDaemonText } from "@/features/nodes/node-daemon-text";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { type DaemonSettings, daemonSettingsQuery } from "@/features/nodes/node-ops-queries";
import { requestFailure } from "@/features/nodes/node-ops-ui";
import { nodeKeys } from "@/features/nodes/node-queries";
import {
  FieldRow,
  numberFieldClass,
  SaveFooter,
  settingsFormClass,
} from "@/features/nodes/node-settings-ui";
import { SuggestInput, type Suggestion } from "@/features/nodes/suggest-input";
import { ApiError, api, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { problemMessage } from "@/lib/problem-messages";

type Drafts = Partial<Record<DaemonField, FieldDraft>>;
type Errors = Partial<Record<DaemonField, string>>;

/** The field a JSON pointer of the panel names (`/trusted_proxies/3`). */
function fieldAt(pointer: string, fields: readonly DaemonField[]): DaemonField | undefined {
  const name = pointer.split("/")[1];
  return fields.find((field) => field === name);
}

/** The edits that differ from what the panel has configured. */
function changedFields(
  fields: readonly DaemonField[],
  edits: Drafts,
  configured: DaemonValues,
): DaemonField[] {
  return fields.filter((field) => {
    const edit = edits[field];
    return edit !== undefined && !sameDraft(edit, draftOf(field, configured));
  });
}

function without(edits: Drafts, fields: readonly DaemonField[]): Drafts {
  return Object.fromEntries(
    Object.entries(edits).filter(([field]) => !fields.includes(field as DaemonField)),
  );
}

export function NodeDaemonForm({
  nodeId,
  settings,
  group,
  editable,
  addresses,
  children,
}: {
  nodeId: string;
  settings: DaemonSettings;
  group: DaemonGroup;
  editable: boolean;
  /** Addresses of the node, suggested for the listeners. */
  addresses: readonly Suggestion[];
  /** A note above the save button. */
  children?: ReactNode;
}) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const sudo = useSudo();
  const text = useDaemonText();
  const formRef = useRef<HTMLFormElement>(null);
  const [edits, setEdits] = useState<Drafts>({});
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [saved, setSaved] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState<{ field: DaemonField } | null>(null);
  const fields = DAEMON_GROUPS[group];
  const { configured } = settings;
  const rows = settings.effective ?? [];
  const changed = changedFields(fields, edits, configured);
  useNodeDraft(changed.length > 0 && !pending);
  useEffect(() => {
    if (focusRequest === null) return;
    // Not the first invalid control: an earlier field may still show a refusal of
    // the node. A field with a choice beside its text has the message at the text.
    const named = (name: string) => formRef.current?.querySelector<HTMLElement>(`[name="${name}"]`);
    const { field } = focusRequest;
    (named(`${field}_value`) ?? named(field))?.focus();
  }, [focusRequest]);

  // "Saved" says nothing any more once the node refused the change or took it back.
  const [seenStatus, setSeenStatus] = useState(settings.status);
  if (settings.status !== seenStatus) {
    setSeenStatus(settings.status);
    if (settings.status === "rejected" || settings.status === "rolled_back") setSaved("");
  }

  const draftFor = (field: DaemonField) => edits[field] ?? draftOf(field, configured);
  const lockedRow = (field: DaemonField) => {
    const row = rowOf(rows, field);
    return row?.locked === true ? row : undefined;
  };
  /** What the node will use: the value set on the node wins over the panel's. */
  const draftInUse = (field: DaemonField) => {
    const locked = lockedRow(field);
    return locked === undefined ? draftFor(field) : draftInForce(locked);
  };

  /** Shows the messages at their fields and goes to the first one. */
  function showErrors(next: Errors) {
    setErrors(next);
    const field = fields.find((candidate) => next[candidate] !== undefined);
    if (field !== undefined) setFocusRequest({ field });
  }

  function edit(field: DaemonField, draft: FieldDraft) {
    setEdits((current) => ({ ...current, [field]: draft }));
    setSaved("");
  }

  function showFailure(error: unknown) {
    if (error instanceof SudoCancelled) return;
    const mapped: Errors = {};
    let unmapped = true;
    if (error instanceof ApiError && error.fieldErrors.length > 0) {
      unmapped = false;
      for (const { pointer } of error.fieldErrors) {
        const field = fieldAt(pointer, fields);
        if (field === undefined) unmapped = true;
        else if (error.code === "validation_failed") mapped[field] = text.refused(field);
        else if (error.code !== undefined) mapped[field] = problemMessage(i18n, error.code);
      }
      // The operator locked a field since this page asked: show it as locked.
      if (error.code === "remote_settings_disabled") {
        void queryClient.invalidateQueries({ queryKey: daemonSettingsQuery(nodeId).queryKey });
      }
    }
    showErrors(mapped);
    if (unmapped) {
      setFormError(requestFailure(i18n, error, t`The settings could not be saved. Try again.`));
    }
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !editable) return;
    setSaved("");
    setFormError(undefined);
    const next: Errors = {};
    const values: Partial<Record<DaemonField, DaemonValues[DaemonField]>> = {};
    for (const field of changed) {
      const parsed = parseDraft(field, draftFor(field));
      if ("problem" in parsed) next[field] = text.problem(parsed.problem);
      else values[field] = parsed.value;
    }
    if (
      group === "listeners" &&
      Object.keys(next).length === 0 &&
      sharedPort(draftInUse("listen"), draftInUse("sftp_listen"))
    ) {
      const field = changed.includes("listen") ? "listen" : "sftp_listen";
      next[field] = text.problem({ kind: "port_shared" });
    }
    showErrors(next);
    if (Object.keys(next).length > 0) return;
    if (changed.length === 0) {
      setSaved(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        const updated = await sudo.run(() =>
          unwrap(
            api.PATCH("/api/application/nodes/{node_id}/daemon-settings", {
              params: { path: { node_id: nodeId } },
              body: values as DaemonUpdate,
            }),
          ),
        );
        const { queryKey } = daemonSettingsQuery(nodeId);
        await queryClient.cancelQueries({ queryKey });
        queryClient.setQueryData(queryKey, updated);
        // A new port changes the node's address in the panel at once.
        void queryClient.invalidateQueries({ queryKey: [...nodeKeys.detail(nodeId), "resources"] });
        setEdits((current) => without(current, changed));
        setSaved(t`Saved. The state of the change is shown at the top of this section.`);
      },
      { onError: showFailure, onSettled: () => setPending(false) },
    );
  }

  /** The refusal of the node belongs to the saved value: an edit hides it. */
  function rejection(field: DaemonField): string | undefined {
    if (settings.status === "pending" || changed.includes(field)) return undefined;
    const entry = settings.rejected_fields.find((candidate) => candidate.field === field);
    if (entry === undefined) return undefined;
    return t`Refused by the node: ${problemMessage(i18n, entry.code)}`;
  }

  /** What the node really uses while a configured value is not in force. */
  function inForce(field: DaemonField): string | undefined {
    const row = rowOf(rows, field);
    if (row === undefined || row.value === null) return undefined;
    const hostZone = field === "timezone" && configured.timezone === null;
    const open = settings.status !== "applied" && configured[field] !== null;
    return hostZone || open ? shownValue(field, row.value) : undefined;
  }

  /** The node's addresses with the port the field has now. */
  function listeners(field: "listen" | "sftp_listen"): Suggestion[] {
    const standard = field === "listen" ? LISTEN_DEFAULT : SFTP_LISTEN_DEFAULT;
    const port = listenPort(draftFor(field).text) ?? listenPort(standard);
    return addresses.map(({ value, note }) => ({
      value: value.includes(":") ? `[${value}]:${port}` : `${value}:${port}`,
      note,
    }));
  }

  const describedBy = (field: DaemonField) =>
    [
      `${id}-${field}-hint`,
      ...(rejection(field) !== undefined ? [`${id}-${field}-rejected`] : []),
      ...(inForce(field) !== undefined ? [`${id}-${field}-in-force`] : []),
      ...(errors[field] !== undefined ? [`${id}-${field}-error`] : []),
    ].join(" ");

  function control(field: DaemonField): ReactNode {
    const draft = draftFor(field);
    const own = (value: string) => edit(field, { mode: "own", text: value });
    const common = {
      id: `${id}-${field}`,
      name: field,
      "aria-invalid": errors[field] !== undefined || rejection(field) !== undefined,
      "aria-describedby": describedBy(field),
    };
    if (isNumberField(field)) {
      const { min, max, standard } = DAEMON_LIMITS[field];
      return (
        <Input
          {...common}
          type="number"
          inputMode="numeric"
          min={min}
          max={max}
          step={1}
          value={draft.text}
          placeholder={String(standard)}
          onChange={(event) => own(event.currentTarget.value)}
          readOnly={!editable}
          autoComplete="off"
          className={numberFieldClass}
        />
      );
    }
    switch (field) {
      case "listen":
        return (
          <SuggestInput
            {...common}
            value={draft.text}
            onChange={own}
            suggestions={listeners(field)}
            triggerLabel={t`Show the addresses of the node`}
            placeholder={LISTEN_DEFAULT}
            readOnly={!editable}
            className="max-w-md"
          />
        );
      case "timezone":
        return <ZoneInput {...common} value={draft.text} onChange={own} readOnly={!editable} />;
      case "log_level":
        return (
          <select
            {...common}
            value={draft.mode === "default" ? "" : draft.text}
            onChange={(event) => edit(field, choiceDraft(event.currentTarget.value))}
            disabled={!editable}
            className={`${selectClass} max-w-md`}
          >
            <option value="">{t`Info (default)`}</option>
            <option value="debug">{t`Debug`}</option>
            <option value="warn">{t`Warnings`}</option>
            <option value="error">{t`Errors only`}</option>
          </select>
        );
      case "edge":
        return (
          <select
            {...common}
            value={draft.mode === "default" ? "" : draft.text}
            onChange={(event) => edit(field, choiceDraft(event.currentTarget.value))}
            disabled={!editable}
            className={`${selectClass} max-w-md`}
          >
            <option value="">{t`None (default)`}</option>
            <option value="cloudflare">Cloudflare</option>
          </select>
        );
      case "sftp_listen":
      case "search_skip":
        return (
          <>
            <select
              {...common}
              value={draft.mode}
              onChange={(event) => {
                const mode = event.currentTarget.value as FieldDraft["mode"];
                edit(field, { mode, text: mode === "own" ? draft.text : "" });
              }}
              disabled={!editable}
              className={`${selectClass} max-w-md`}
            >
              {field === "sftp_listen" ? (
                <>
                  <option value="default">{t`Default (${SFTP_LISTEN_DEFAULT})`}</option>
                  <option value="own">{t`Own address`}</option>
                  <option value="none">{t`SFTP off`}</option>
                </>
              ) : (
                <>
                  <option value="default">{t`Default (${SEARCH_SKIP_DEFAULT.join(", ")})`}</option>
                  <option value="own">{t`Own list`}</option>
                  <option value="none">{t`Skip none`}</option>
                </>
              )}
            </select>
            {draft.mode === "own" &&
              (field === "sftp_listen" ? (
                <SuggestInput
                  name={`${field}_value`}
                  aria-label={t`SFTP address with port`}
                  aria-invalid={common["aria-invalid"]}
                  aria-describedby={common["aria-describedby"]}
                  value={draft.text}
                  onChange={own}
                  suggestions={listeners(field)}
                  triggerLabel={t`Show the addresses of the node`}
                  placeholder={SFTP_LISTEN_DEFAULT}
                  readOnly={!editable}
                  className="max-w-md"
                />
              ) : (
                <ListArea
                  {...common}
                  id={`${id}-${field}-value`}
                  name={`${field}_value`}
                  label={t`Directory names, one per line`}
                  value={draft.text}
                  onChange={own}
                  readOnly={!editable}
                />
              ))}
          </>
        );
      case "trusted_proxies":
      case "extra_origins":
        return <ListArea {...common} value={draft.text} onChange={own} readOnly={!editable} />;
      case "cpu_burst":
        return null;
    }
  }

  function notes(field: DaemonField): ReactNode {
    const refused = rejection(field);
    const value = inForce(field);
    return (
      <>
        {refused !== undefined && (
          <p
            id={`${id}-${field}-rejected`}
            className="text-sm font-medium break-words text-destructive"
            data-rejected={field}
          >
            {refused}
          </p>
        )}
        {value !== undefined && (
          <p
            id={`${id}-${field}-in-force`}
            className="text-sm break-words text-muted-foreground"
            data-in-force={field}
          >
            <Trans>
              In force on the node: <Mono>{value === "" ? "–" : value}</Mono>
            </Trans>
          </p>
        )}
      </>
    );
  }

  const open = fields.some((field) => lockedRow(field) === undefined);
  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className={settingsFormClass}
      data-node-daemon={group}
    >
      {fields.map((field) => {
        const locked = lockedRow(field);
        if (locked !== undefined) {
          return (
            <LockedField
              key={field}
              id={`${id}-${field}`}
              label={text.label(field)}
              hint={text.hint(field)}
              value={locked.value}
              envKey={locked.env_key}
              field={field}
            />
          );
        }
        if (field === "cpu_burst") {
          return (
            <FieldRow
              key={field}
              fieldId={`${id}-${field}`}
              label={text.label(field)}
              hint={text.hint(field)}
              error={errors[field]}
              toggle={
                <SettingsToggle
                  id={`${id}-${field}`}
                  name={field}
                  checked={draftFor(field).mode === "default"}
                  disabled={!editable}
                  onChange={(event) =>
                    edit(field, choiceDraft(event.currentTarget.checked ? "" : "false"))
                  }
                  aria-describedby={describedBy(field)}
                />
              }
            >
              {notes(field)}
            </FieldRow>
          );
        }
        return (
          <FieldRow
            key={field}
            fieldId={`${id}-${field}`}
            label={text.label(field)}
            hint={text.hint(field)}
            error={errors[field]}
          >
            {control(field)}
            {notes(field)}
          </FieldRow>
        );
      })}
      {editable && open && (
        <SaveFooter
          label={<SaveLabel group={group} />}
          pending={pending}
          error={formError}
          note={children}
        >
          <p role="status" className="text-sm empty:sr-only">
            {saved}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}

/** A choice whose empty option is the default. */
function choiceDraft(value: string): FieldDraft {
  return value === "" ? { mode: "default", text: "" } : { mode: "own", text: value };
}

function SaveLabel({ group }: { group: DaemonGroup }) {
  switch (group) {
    case "listeners":
      return <Trans>Save addresses</Trans>;
    case "containers":
      return <Trans>Save containers and logs</Trans>;
    case "files":
      return <Trans>Save files and downloads</Trans>;
    case "browser":
      return <Trans>Save proxies and browser access</Trans>;
  }
}

/** The operator set this field on the node: its value, and the key that unlocks it. */
function LockedField({
  id,
  label,
  hint,
  value,
  envKey,
  field,
}: {
  id: string;
  label: string;
  hint: string;
  value: string | null;
  envKey: string | null;
  field: DaemonField;
}) {
  return (
    <FieldRow fieldId={id} label={label} hint={hint}>
      <Input
        id={id}
        value={value === null ? "" : shownValue(field, value)}
        readOnly
        translate="no"
        className={
          isNumberField(field)
            ? numberFieldClass
            : "max-w-md font-mono read-only:bg-muted dark:read-only:bg-muted"
        }
        aria-describedby={`${id}-hint ${id}-locked`}
      />
      <p id={`${id}-locked`} className="flex items-start gap-1.5 text-sm" data-locked-field={field}>
        <LockIcon aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
        <span className="min-w-0 break-words">
          {envKey === null ? (
            <Trans>Set on the node; it cannot be changed here.</Trans>
          ) : (
            <Trans>
              Set on the node with <Mono>{envKey}</Mono>. Remove it there and restart the daemon to
              change the value here.
            </Trans>
          )}
        </span>
      </p>
    </FieldRow>
  );
}

function ListArea({
  value,
  onChange,
  label,
  ...props
}: {
  id: string;
  name: string;
  /** Without it, the label of the row names the field. */
  label?: string;
  value: string;
  onChange: (value: string) => void;
  readOnly: boolean;
  "aria-invalid": boolean;
  "aria-describedby": string;
}) {
  return (
    <textarea
      {...props}
      aria-label={label}
      rows={3}
      value={value}
      onChange={(event) => onChange(event.currentTarget.value)}
      autoComplete="off"
      autoCapitalize="none"
      spellCheck={false}
      translate="no"
      className={`${textareaClass} max-w-md font-mono`}
    />
  );
}

/** The time zones as suggestions; a zone only the node knows can be typed. */
function ZoneInput({
  value,
  onChange,
  readOnly,
  ...props
}: {
  id: string;
  name: string;
  value: string;
  onChange: (value: string) => void;
  readOnly: boolean;
  "aria-invalid": boolean;
  "aria-describedby": string;
}) {
  const { t, i18n } = useLingui();
  // 400 zones with their names in two languages: made once, not per keystroke.
  const [zones] = useState(() =>
    zoneList("", "").map((zone) => ({ value: zone, search: zoneSearchText(zone, i18n.locale) })),
  );
  return (
    <SuggestInput
      {...props}
      value={value}
      onChange={onChange}
      suggestions={zones}
      matches={(item, query) => matchesZone(item.search ?? "", query)}
      triggerLabel={t`Show all time zones`}
      placeholder={t`Time zone of the host`}
      readOnly={readOnly}
      className="max-w-md placeholder:font-sans"
    />
  );
}
