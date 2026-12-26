// TASK-0592 AC-01: the fields of the container limits (container-model.ts),
// shared by the create form and the edit sheet. Every field says what it does
// when it is left alone: the node's own default, with its value where the
// viewer may read the node.
import { Trans, useLingui } from "@lingui/react/macro";
import { PlusIcon, Trash2Icon } from "lucide-react";
import { type ReactNode, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  CONTAINER_BOUNDS,
  type ContainerNumberField,
  type ContainerProblem,
  type ContainerValues,
  DOCKER_LABELS_MAX,
  labelKeyField,
  labelValueField,
  type NodeDefaults,
} from "@/features/admin-servers/container-model";
import { selectClass } from "@/features/eggs/form-fields";
import type { FieldErrors } from "@/features/resources/resource-fields";
import { inputUnits } from "@/lib/format";

/** The text of a refused container field. */
export function useContainerProblemText() {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  return (field: string, problem: ContainerProblem): string => {
    switch (problem) {
      case "range": {
        const { min, max } =
          CONTAINER_BOUNDS[field in CONTAINER_BOUNDS ? (field as ContainerNumberField) : "pids"];
        return t`Enter a whole number from ${n(min)} to ${n(max)}.`;
      }
      case "pids_kept":
        return t`The process limit of a server can be changed, but not removed. Enter a number.`;
      case "exec":
        return t`Select one of the listed values.`;
      case "too_many_labels":
        return t`A server can have at most ${n(DOCKER_LABELS_MAX)} labels. Remove some first.`;
      case "label_key":
        return t`A name has 1 to 128 letters, digits, dots, underscores or hyphens and starts with a letter or digit.`;
      case "label_reserved":
        return t`Names that start with halvo., com.docker., io.containerd. or org.opencontainers. are reserved.`;
      case "label_duplicate":
        return t`Another label already has this name.`;
      case "label_value":
        return t`A value may be at most 256 bytes.`;
      case "label_refused":
        return t`The panel refused this label. Check its name and value.`;
    }
  };
}

/** The texts of all `problems` by field, for the form's error map. */
export function useContainerErrors() {
  const text = useContainerProblemText();
  return (problems: Partial<Record<string, ContainerProblem>>): FieldErrors =>
    Object.fromEntries(
      Object.entries(problems).flatMap(([field, problem]) =>
        problem === undefined ? [] : [[field, text(field, problem)]],
      ),
    );
}

function Field({
  id,
  label,
  hint,
  error,
  children,
}: {
  id: string;
  label: string;
  hint: ReactNode;
  error: string | undefined;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      {children}
      <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
        {hint}
      </p>
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

export function ContainerFields({
  formId,
  errors,
  current,
  defaults,
  limitsLocked,
  inSheet,
  onLabelsRemoved,
}: {
  formId: string;
  errors: FieldErrors;
  /** The stored values, or `NEW_CONTAINER` for a server that does not exist yet. */
  current: ContainerValues;
  /** The node's defaults; undefined while no node is chosen or it cannot be read. */
  defaults: NodeDefaults | undefined;
  /** Swap and PID limit cannot be changed (they travel with the unlimited flags). */
  limitsLocked?: boolean;
  /** The sheet's title already names the group; its legend is for screen readers only. */
  inSheet?: boolean;
  /** Removing a row fires no input event, so a sheet hears of it here. */
  onLabelsRemoved?: (() => void) | undefined;
}) {
  const { t, i18n } = useLingui();
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const mib = inputUnits.mib();
  const control = (field: string) => ({
    id: `${formId}-${field}`,
    name: field,
    "aria-invalid": errors[field] !== undefined,
    "aria-describedby": `${formId}-${field}-hint${errors[field] !== undefined ? ` ${formId}-${field}-error` : ""}`,
  });
  const number = (field: ContainerNumberField) => ({
    ...control(field),
    type: "number",
    // The numeric keypad of a phone has no minus sign for -1.
    inputMode: field === "swap_mib" ? ("text" as const) : ("numeric" as const),
    min: CONTAINER_BOUNDS[field].min,
    max: CONTAINER_BOUNDS[field].max,
    step: 1,
    autoComplete: "off",
    className: "h-10 tabular-nums",
  });

  let pidsHint: string;
  if (current.pids !== undefined) {
    pidsHint =
      defaults === undefined
        ? t`This server has its own limit. It can be changed, but not removed.`
        : t`This server has its own limit; the node's default is ${n(defaults.pids)}. It can be changed, but not removed.`;
  } else {
    pidsHint =
      defaults === undefined
        ? t`Empty: the server follows its node. Once set, the limit can be changed, but not removed.`
        : t`Empty: the server follows its node, currently ${n(defaults.pids)}. Once set, the limit can be changed, but not removed.`;
  }
  const nodeExec =
    defaults === undefined
      ? t`Follow the node`
      : defaults.tmpfs_exec
        ? t`Follow the node (currently allowed)`
        : t`Follow the node (currently not allowed)`;

  return (
    <fieldset className="flex min-w-0 flex-col gap-5" data-container-fields="">
      <legend className={inSheet === true ? "sr-only" : "mb-3 text-sm font-medium"}>
        <Trans>Container limits</Trans>
      </legend>
      <div className="grid min-w-0 gap-5 sm:grid-cols-2 sm:items-start">
        <Field
          id={`${formId}-swap_mib`}
          label={t`Swap (${mib})`}
          hint={t`On top of the RAM. 0 turns swap off (default), -1 allows unlimited swap.`}
          error={errors.swap_mib}
        >
          <Input
            {...number("swap_mib")}
            defaultValue={current.swap}
            disabled={limitsLocked === true}
          />
        </Field>
        <Field
          id={`${formId}-pids`}
          label={t`Process limit (with threads)`}
          hint={pidsHint}
          error={errors.pids}
        >
          <Input
            {...number("pids")}
            defaultValue={current.pids ?? ""}
            disabled={limitsLocked === true}
          />
        </Field>
        <Field
          id={`${formId}-tmpfs_size_mib`}
          label={t`Size of /tmp (${mib})`}
          hint={
            defaults === undefined
              ? t`Empty: the server follows its node.`
              : t`Empty: the server follows its node, currently ${n(defaults.tmpfs_size_mib)}.`
          }
          error={errors.tmpfs_size_mib}
        >
          <Input {...number("tmpfs_size_mib")} defaultValue={current.tmpfsSize ?? ""} />
        </Field>
        <Field
          id={`${formId}-tmpfs_exec`}
          label={t`Run programs from /tmp`}
          hint={t`Some plugins load native libraries from /tmp, for example for SQLite, and fail without it.`}
          error={errors.tmpfs_exec}
        >
          <select
            {...control("tmpfs_exec")}
            className={selectClass}
            defaultValue={
              current.tmpfsExec === undefined ? "node" : current.tmpfsExec ? "on" : "off"
            }
          >
            <option value="node">{nodeExec}</option>
            <option value="on">{t`Allowed`}</option>
            <option value="off">{t`Not allowed`}</option>
          </select>
        </Field>
      </div>
      <LabelRows
        formId={formId}
        errors={errors}
        initial={current.labels}
        onRemoved={onLabelsRemoved}
      />
    </fieldset>
  );
}

function LabelRows({
  formId,
  errors,
  initial,
  onRemoved,
}: {
  formId: string;
  errors: FieldErrors;
  initial: ContainerValues["labels"];
  onRemoved: (() => void) | undefined;
}) {
  const { t } = useLingui();
  const [rows, setRows] = useState(() =>
    initial.map((label, index) => ({ id: String(index), ...label })),
  );
  const next = useRef(initial.length);
  const addRef = useRef<HTMLButtonElement>(null);
  const listError = errors.docker_labels;
  const hintId = `${formId}-docker_labels-hint`;
  const errorId = `${formId}-docker_labels-error`;

  function add() {
    const id = String(next.current);
    next.current += 1;
    setRows((current) => [...current, { id, key: "", value: "" }]);
    // Focus the new name field once it is rendered.
    requestAnimationFrame(() => document.getElementById(`${formId}-${labelKeyField(id)}`)?.focus());
  }

  function input(field: string, defaultValue: string) {
    const error = errors[field];
    return (
      <>
        <Input
          id={`${formId}-${field}`}
          name={field}
          defaultValue={defaultValue}
          className="h-10 font-mono"
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined ? `${formId}-${field}-error` : undefined}
        />
        {error !== undefined && (
          <p id={`${formId}-${field}-error`} className="text-sm break-words text-destructive">
            {error}
          </p>
        )}
      </>
    );
  }

  return (
    <fieldset className="flex min-w-0 flex-col gap-3" aria-describedby={hintId}>
      <legend className="mb-1.5 text-sm font-medium">
        <Trans>Docker labels</Trans>
      </legend>
      <p id={hintId} className="text-sm break-words text-muted-foreground">
        <Trans>
          For tools that read the labels of a container, such as a reverse proxy or monitoring.
        </Trans>
      </p>
      {rows.length > 0 && (
        <ul className="flex flex-col divide-y rounded-lg border" aria-label={t`Docker labels`}>
          {rows.map((row, index) => {
            const keyField = labelKeyField(row.id);
            const valueField = labelValueField(row.id);
            const position = index + 1;
            return (
              <li
                key={row.id}
                className="grid min-w-0 gap-3 p-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] sm:items-start"
              >
                <div className="flex min-w-0 flex-col gap-1.5">
                  <Label htmlFor={`${formId}-${keyField}`}>{t`Label name`}</Label>
                  {input(keyField, row.key)}
                </div>
                <div className="flex min-w-0 flex-col gap-1.5">
                  <Label htmlFor={`${formId}-${valueField}`}>{t`Value`}</Label>
                  {input(valueField, row.value)}
                </div>
                <Button
                  type="button"
                  variant="outline"
                  // Level with the inputs, whose labels stand above them.
                  className="justify-self-start sm:mt-[1.3125rem]"
                  onClick={() => {
                    setRows((current) => current.filter((other) => other.id !== row.id));
                    onRemoved?.();
                    addRef.current?.focus();
                  }}
                >
                  <Trash2Icon aria-hidden="true" />
                  <span>{t`Remove`}</span>
                  <span className="sr-only">{t`: label ${position}`}</span>
                </Button>
              </li>
            );
          })}
        </ul>
      )}
      <Button
        ref={addRef}
        type="button"
        variant="outline"
        className="self-start"
        onClick={add}
        aria-describedby={listError !== undefined ? errorId : undefined}
        // No single field is wrong: the focus of the form's errors lands here.
        data-list-error={listError !== undefined ? "" : undefined}
      >
        <PlusIcon aria-hidden="true" />
        <Trans>Add label</Trans>
      </Button>
      {listError !== undefined && (
        <p id={errorId} className="text-sm break-words text-destructive">
          {listError}
        </p>
      )}
    </fieldset>
  );
}
