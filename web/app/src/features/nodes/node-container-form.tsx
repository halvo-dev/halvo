// TASK-0592 AC-01 (F2-ER-08, F2-ER-09, F2-ER-10, F2-ER-12, F2-ER-14): the
// container defaults of a node (NodeSettings, TASK-0508). Three groups with one
// request each: a daemon can know the container defaults and still refuse the
// console limits, and a refused update saves nothing. The node applies them
// from NodeLink v1.11; the panel answers a non-default value for an older node
// with 503 feature_unavailable. The MTU of the server network (TASK-0675) is a
// group of its own because it is in force only once the node has recreated its
// network (node-bridge-mtu.tsx). A field the node keeps at its own value is
// read-only (TASK-0682).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { SettingsToggle } from "@/components/layout/settings-layout";
import { Input } from "@/components/ui/input";
import { textareaClass } from "@/features/eggs/form-fields";
import { LockedNote, lockedFieldsOf } from "@/features/nodes/locked-fields";
import { useMayManageNode } from "@/features/nodes/node-access";
import { BridgeMtuNotice } from "@/features/nodes/node-bridge-mtu";
import {
  CONTAINER_DEFAULTS,
  CONTAINER_LIMITS,
  type ContainerNumberField,
  type ContainerSwitchField,
  DNS_SERVERS_MAX,
  numberText,
  parseDnsServers,
  parseNumber,
  unappliedReason,
} from "@/features/nodes/node-container-model";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { daemonSettingsQuery } from "@/features/nodes/node-ops-queries";
import { nodeKeys } from "@/features/nodes/node-queries";
import {
  FieldRow,
  numberFieldClass,
  SaveFooter,
  settingsFormClass,
} from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type NodeSettings, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { inputUnits } from "@/lib/format";
import { problemMessage } from "@/lib/problem-messages";

export type ContainerGroup = "containers" | "network" | "console";
type Field = ContainerNumberField | ContainerSwitchField | "dns_servers";
type Errors = Partial<Record<Field, string>>;

const NUMBERS: Record<ContainerGroup, readonly ContainerNumberField[]> = {
  containers: ["pids", "tmpfs_size_mib"],
  network: ["bridge_mtu"],
  console: ["console_lines_per_second", "console_backlog_lines"],
};
const SWITCHES: Record<ContainerGroup, readonly ContainerSwitchField[]> = {
  containers: ["tmpfs_exec", "chown_on_start"],
  network: [],
  console: [],
};

const FOOTER: Record<ContainerGroup, { label: ReactNode; note: ReactNode }> = {
  containers: {
    label: <Trans>Save container defaults</Trans>,
    note: (
      <Trans>
        Applies to every server without its own value at its next start. The node needs daemon
        protocol version 1.11; for an older node, only the default values can be saved.
      </Trans>
    ),
  },
  network: {
    label: <Trans>Save MTU</Trans>,
    note: (
      <Trans>
        Applies to all servers of this node. Running servers are not interrupted: the node recreates
        its network for the new value only when no server uses it.
      </Trans>
    ),
  },
  console: {
    label: <Trans>Save console limits</Trans>,
    note: (
      <Trans>
        Applies to all servers of this node. The node's daemon must support these limits; otherwise
        only the default values can be saved.
      </Trans>
    ),
  },
};

interface Draft {
  numbers: Record<ContainerNumberField, string>;
  switches: Record<ContainerSwitchField, boolean>;
  /** One address per line. */
  dns: string;
}

function draftOf(settings: NodeSettings | undefined): Draft {
  const number = (field: ContainerNumberField) =>
    numberText(field, settings?.[field] ?? CONTAINER_DEFAULTS[field]);
  return {
    numbers: {
      pids: number("pids"),
      tmpfs_size_mib: number("tmpfs_size_mib"),
      bridge_mtu: number("bridge_mtu"),
      console_lines_per_second: number("console_lines_per_second"),
      console_backlog_lines: number("console_backlog_lines"),
    },
    switches: {
      tmpfs_exec: settings?.tmpfs_exec ?? false,
      chown_on_start: settings?.chown_on_start ?? false,
    },
    dns: (settings?.dns_servers ?? []).join("\n"),
  };
}

/** The input without what was typed into a field before the node locked it. */
function withoutLocked(input: Draft, stored: Draft, locked: ReadonlySet<string>): Draft {
  const keep = <T extends object>(typed: T, kept: T): T =>
    ({
      ...typed,
      ...Object.fromEntries(Object.entries(kept).filter(([field]) => locked.has(field))),
    }) as T;
  return {
    numbers: keep(input.numbers, stored.numbers),
    switches: keep(input.switches, stored.switches),
    dns: locked.has("dns_servers") ? stored.dns : input.dns,
  };
}

export function NodeContainerForm({ node, group }: { node: Node; group: ContainerGroup }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const settings = node.settings;
  const stored = draftOf(settings);
  // SPEC-0014 D59: a locked field shows the stored value and is never sent.
  const locked = lockedFieldsOf(node);
  const [input, setInput] = useState(stored);
  const draft = withoutLocked(input, stored, locked);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  const mayManage = useMayManageNode(node.id);
  const numbers = NUMBERS[group];
  const switches = SWITCHES[group];
  const withDns = group === "containers";
  const mayEdit = (field: Field) => mayManage && !locked.has(field);
  const editable =
    numbers.some(mayEdit) || switches.some(mayEdit) || (withDns && mayEdit("dns_servers"));
  const dirty =
    numbers.some((field) => draft.numbers[field] !== stored.numbers[field]) ||
    switches.some((field) => draft.switches[field] !== stored.switches[field]) ||
    (withDns && draft.dns !== stored.dns);
  useNodeDraft(dirty && !pending);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const mib = inputUnits.mib();

  function numberLabel(field: ContainerNumberField): string {
    switch (field) {
      case "pids":
        return t`Process limit per server`;
      case "tmpfs_size_mib":
        return t`Size of /tmp (${mib})`;
      case "bridge_mtu":
        return t`MTU of the server network`;
      case "console_lines_per_second":
        return t`Console lines per second`;
      case "console_backlog_lines":
        return t`Console lines kept`;
    }
  }

  function numberHint(field: ContainerNumberField): string {
    const { min, max } = CONTAINER_LIMITS[field];
    const standard = CONTAINER_DEFAULTS[field];
    switch (field) {
      case "pids":
        return t`${n(min)} to ${n(max)}, default ${n(standard)}. Processes and threads one server may run; a server can have its own limit.`;
      case "tmpfs_size_mib":
        return t`${n(min)} to ${n(max)}, default ${n(standard)}. Temporary files in memory; a server can have its own size.`;
      case "bridge_mtu":
        return t`${n(min)} to ${n(max)}. Empty uses Docker's default, normally ${n(1500)}. A smaller value helps when the node's own connection carries less, for example through a VPN or a tunnel.`;
      case "console_lines_per_second":
        return t`${n(min)} to ${n(max)}, default ${n(standard)}. Output beyond this rate is dropped; short bursts may be twice as fast.`;
      case "console_backlog_lines":
        return t`${n(min)} to ${n(max)}, default ${n(standard)}. Earlier lines a person sees when the console opens.`;
    }
  }

  const switchText: Record<ContainerSwitchField, { label: string; hint: string }> = {
    tmpfs_exec: {
      label: t`Run programs from /tmp`,
      hint: t`Some plugins load native libraries from /tmp and need this. Off by default; a server can have its own setting.`,
    },
    chown_on_start: {
      label: t`Repair file ownership at every start`,
      hint: t`Gives all files of a server back to its user before it starts. Off by default; large servers start more slowly.`,
    },
  };

  function rangeError(field: ContainerNumberField): string {
    const { min, max } = CONTAINER_LIMITS[field];
    if (field === "bridge_mtu") {
      return t`Enter a whole number from ${n(min)} to ${n(max)}, or leave the field empty for Docker's default.`;
    }
    return t`Enter a whole number from ${n(min)} to ${n(max)}.`;
  }

  function dnsError(problem: NonNullable<ReturnType<typeof parseDnsServers>["problem"]>): string {
    const { kind, value } = problem;
    switch (kind) {
      case "too_many":
        return t`Enter at most ${n(DNS_SERVERS_MAX)} DNS servers.`;
      case "duplicate":
        return t`${value} is listed twice.`;
      case "invalid":
        return t`${value} is not an IPv4 or IPv6 address.`;
      case "refused":
        return t`${value} cannot be used: loopback, link-local, multicast and unspecified addresses are not reachable from a server.`;
    }
  }

  function unappliedText(field: Field): string | undefined {
    switch (unappliedReason(settings, field)) {
      case "node_outdated":
        return t`Not applied: the node's daemon is too old for this setting.`;
      case "feature_unavailable":
        return t`Not applied: the node's daemon does not support this setting.`;
      case undefined:
        return undefined;
    }
  }

  function showFailure(error: unknown) {
    if (error instanceof ApiError && error.code === "feature_unavailable") {
      setFormError(
        t`The node's daemon is too old for these settings or does not support them. Only the default values can be saved until the node is updated; nothing was saved.`,
      );
      return;
    }
    if (error instanceof ApiError && error.code === "validation_failed") {
      const mapped: Errors = {};
      let unmapped = error.fieldErrors.length === 0;
      for (const { pointer } of error.fieldErrors) {
        const field = numbers.find((name) => pointer === `/${name}`);
        if (field !== undefined) mapped[field] = rangeError(field);
        else if (withDns && pointer.startsWith("/dns_servers")) {
          mapped.dns_servers = t`The panel refused a DNS server. Addresses of the panel, of this node and of cloud metadata services cannot be used.`;
        } else unmapped = true;
      }
      setErrors(mapped);
      if (unmapped) setFormError(problemMessage(i18n, "validation_failed"));
      setFocusRequest((count) => count + 1);
      return;
    }
    setFormError(failureText(i18n, error, t`The settings could not be saved. Try again.`));
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !editable) return;
    setStatus("");
    setFormError(undefined);
    const next: Errors = {};
    const changes: Partial<Schemas["NodeSettingsUpdate"]> = {};
    for (const field of numbers) {
      const raw = draft.numbers[field].trim();
      // Text that is no number reads as "", which would be Docker's default MTU.
      const control = formRef.current?.elements.namedItem(field);
      const unreadable = control instanceof HTMLInputElement && control.validity.badInput;
      if (raw === stored.numbers[field] && !unreadable) continue;
      const value = unreadable ? undefined : parseNumber(field, raw);
      if (value === undefined) next[field] = rangeError(field);
      else changes[field] = value;
    }
    for (const field of switches) {
      if (draft.switches[field] !== stored.switches[field]) {
        changes[field] = draft.switches[field];
      }
    }
    if (withDns && draft.dns !== stored.dns) {
      const { servers, problem } = parseDnsServers(draft.dns);
      if (problem !== undefined) next.dns_servers = dnsError(problem);
      else if (servers.join("\n") !== stored.dns) changes.dns_servers = servers;
    }
    setErrors(next);
    if (Object.keys(next).length > 0) {
      setFocusRequest((count) => count + 1);
      return;
    }
    if (Object.keys(changes).length === 0) {
      setStatus(t`Nothing to save: nothing was changed.`);
      return;
    }
    setPending(true);
    await attempt(
      async () => {
        const updated = await unwrap(
          api.PATCH("/api/application/nodes/{node_id}", {
            params: { path: { node_id: node.id } },
            body: {
              disk_overallocation_percent: null,
              memory_overallocation_percent: null,
              reserved_shared_cores: null,
              memory_reserve_mib: null,
              ...changes,
            },
          }),
        );
        queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
        void queryClient.invalidateQueries({ queryKey: nodeKeys.list() });
        if (group === "network") {
          void queryClient.invalidateQueries({ queryKey: daemonSettingsQuery(node.id).queryKey });
        }
        setInput(draftOf(updated.settings));
        setStatus(t`The settings were saved.`);
      },
      { onError: showFailure, onSettled: () => setPending(false) },
    );
  }

  function unappliedNote(field: Field): ReactNode {
    const text = unappliedText(field);
    if (text === undefined) return null;
    return (
      <p
        id={`${id}-${field}-unapplied`}
        className="text-sm font-medium break-words text-warning"
        data-unapplied={field}
      >
        {text}
      </p>
    );
  }
  const lockedNote = (field: Field): ReactNode =>
    locked.has(field) ? <LockedNote id={`${id}-${field}-locked`} field={field} /> : null;
  const describedBy = (field: Field) =>
    [
      `${id}-${field}-hint`,
      ...(unappliedText(field) !== undefined ? [`${id}-${field}-unapplied`] : []),
      ...(locked.has(field) ? [`${id}-${field}-locked`] : []),
      ...(errors[field] !== undefined ? [`${id}-${field}-error`] : []),
    ].join(" ");

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className={settingsFormClass}
      data-node-containers={group}
    >
      {numbers.map((field) => (
        <FieldRow
          key={field}
          fieldId={`${id}-${field}`}
          label={numberLabel(field)}
          hint={numberHint(field)}
          error={errors[field]}
        >
          <Input
            id={`${id}-${field}`}
            name={field}
            type="number"
            inputMode="numeric"
            min={CONTAINER_LIMITS[field].min}
            max={CONTAINER_LIMITS[field].max}
            step={1}
            value={draft.numbers[field]}
            placeholder={field === "bridge_mtu" ? t`Default` : undefined}
            onChange={(event) => {
              const value = event.currentTarget.value;
              setInput((current) => ({
                ...current,
                numbers: { ...current.numbers, [field]: value },
              }));
            }}
            readOnly={!mayEdit(field)}
            autoComplete="off"
            className={numberFieldClass}
            aria-invalid={errors[field] !== undefined}
            aria-describedby={describedBy(field)}
          />
          {unappliedNote(field)}
          {lockedNote(field)}
          {field === "bridge_mtu" && !locked.has(field) && <BridgeMtuNotice node={node} />}
        </FieldRow>
      ))}
      {switches.map((field) => (
        <FieldRow
          key={field}
          fieldId={`${id}-${field}`}
          label={switchText[field].label}
          hint={switchText[field].hint}
          toggle={
            <SettingsToggle
              id={`${id}-${field}`}
              name={field}
              checked={draft.switches[field]}
              disabled={!mayEdit(field)}
              onChange={(event) => {
                const { checked } = event.currentTarget;
                setInput((current) => ({
                  ...current,
                  switches: { ...current.switches, [field]: checked },
                }));
              }}
              aria-describedby={describedBy(field)}
            />
          }
        >
          {unappliedNote(field)}
          {lockedNote(field)}
        </FieldRow>
      ))}
      {withDns && (
        <FieldRow
          fieldId={`${id}-dns_servers`}
          label={<Trans>DNS servers</Trans>}
          hint={
            <Trans>
              Up to three addresses for all servers of this node, one per line. Empty uses the DNS
              servers of Docker.
            </Trans>
          }
          error={errors.dns_servers}
        >
          <textarea
            id={`${id}-dns_servers`}
            name="dns_servers"
            rows={3}
            value={draft.dns}
            onChange={(event) => {
              const { value } = event.currentTarget;
              setInput((current) => ({ ...current, dns: value }));
            }}
            readOnly={!mayEdit("dns_servers")}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            className={`${textareaClass} max-w-md font-mono`}
            aria-invalid={errors.dns_servers !== undefined}
            aria-describedby={describedBy("dns_servers")}
          />
          {unappliedNote("dns_servers")}
          {lockedNote("dns_servers")}
        </FieldRow>
      )}
      {editable && (
        <SaveFooter
          label={FOOTER[group].label}
          pending={pending}
          error={formError}
          note={FOOTER[group].note}
        >
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}
