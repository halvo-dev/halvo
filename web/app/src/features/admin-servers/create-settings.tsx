// TASK-0597: the closed group "More settings" of the create form. The page
// stays as short as it was; everything here is optional and says where its
// value comes from when it is left alone.
import { useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { type CrashErrors, CrashFields } from "@/features/admin-servers/crash-fields";
import { type CreateSettings, effectiveMode } from "@/features/admin-servers/create-settings-model";
import {
  forcedIpRefusal,
  networkModes,
  nodeCrashDefaults,
  nodeGap,
} from "@/features/admin-servers/lifecycle-model";
import { NetworkModeField, useNetworkModeName } from "@/features/admin-servers/network-mode";
import {
  AutostartField,
  CheckRow,
  ServerTimezoneField,
} from "@/features/admin-servers/runtime-fields";
import { textareaClass } from "@/features/eggs/form-fields";
import { OwnCommandField } from "@/features/startup/own-command";
import type { KnownValue } from "@/features/startup/shell-line";
import type { Node } from "@/lib/api";

type Errors = Readonly<Partial<Record<string, string>>>;

function TextRow({
  id,
  label,
  hint,
  error,
  children,
}: {
  id: string;
  label: string;
  hint?: ReactNode;
  error: string | undefined;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      {children}
      {hint !== undefined && (
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </div>
  );
}

function describedBy(id: string, hint: boolean, error: boolean): string | undefined {
  const ids = [...(hint ? [`${id}-hint`] : []), ...(error ? [`${id}-error`] : [])];
  return ids.length > 0 ? ids.join(" ") : undefined;
}

/** The errors of the crash fields, which the form keeps as `crash:<field>`. */
function crashErrors(errors: Errors): CrashErrors {
  const found: CrashErrors = {};
  for (const field of [
    "enabled",
    "clean_exit_is_crash",
    "lock_seconds",
    "excerpt_lines",
  ] as const) {
    const error = errors[`crash:${field}`];
    if (error !== undefined) found[field] = error;
  }
  return found;
}

export function CreateSettingsFields({
  formId,
  settings,
  onChange,
  errors,
  node,
  mayAllocate,
  takesPort,
  command,
}: {
  formId: string;
  settings: CreateSettings;
  onChange: (change: Partial<CreateSettings>) => void;
  errors: Errors;
  /** The chosen node, where the viewer may read it. */
  node: Node | undefined;
  mayAllocate: boolean;
  takesPort: boolean;
  /** The egg's command, for an egg in shell mode that the viewer may override. */
  command: { eggLine: string; known: (key: string) => KnownValue } | undefined;
}) {
  const { t } = useLingui();
  const modeName = useNetworkModeName();
  const field = (name: string) => `${formId}-${name}`;
  const described = (name: string, hint: boolean) =>
    describedBy(field(name), hint, errors[name] !== undefined);
  const standard = effectiveMode({ mode: "node", networkName: "" }, node).mode;
  const gap = nodeGap(node);
  const standardName = standard === undefined ? undefined : modeName(standard);
  const forceRefused = forcedIpRefusal(effectiveMode(settings, node).mode, node);

  return (
    <>
      <div className="grid min-w-0 gap-5 sm:grid-cols-2 sm:items-start">
        <TextRow
          id={field("description")}
          label={t`Description`}
          hint={t`Shown to everyone who can see the server.`}
          error={errors.description}
        >
          <textarea
            id={field("description")}
            rows={3}
            value={settings.description}
            onChange={(event) => onChange({ description: event.currentTarget.value })}
            className={textareaClass}
            aria-invalid={errors.description !== undefined}
            aria-describedby={described("description", true)}
          />
        </TextRow>
        <TextRow
          id={field("external_id")}
          label={t`External ID`}
          hint={t`For billing systems; unique across servers. Leave it empty for none.`}
          error={errors.external_id}
        >
          <Input
            id={field("external_id")}
            value={settings.externalId}
            onChange={(event) => onChange({ externalId: event.currentTarget.value })}
            maxLength={64}
            autoComplete="off"
            spellCheck={false}
            className="h-10 font-mono"
            aria-invalid={errors.external_id !== undefined}
            aria-describedby={described("external_id", true)}
          />
        </TextRow>
      </div>
      <CheckRow
        id={field("start_on_completion")}
        label={t`Start the server when it is ready`}
        hint={t`One start after a successful creation and installation. Without it, the server stays offline until someone starts it.`}
        checked={settings.startOnCompletion}
        onChange={(startOnCompletion) => onChange({ startOnCompletion })}
        error={errors.start_on_completion}
      />
      {command !== undefined && (
        <OwnCommandField
          id={field("startup_command")}
          own={settings.own}
          eggLine={command.eggLine}
          onChange={(own) => onChange({ own })}
          error={errors.startup_command}
          known={command.known}
        />
      )}
      <CrashFields
        id={field("crash")}
        draft={settings.crash}
        onChange={(crash) => onChange({ crash })}
        defaults={nodeCrashDefaults(node?.settings)}
        gap={gap}
        errors={crashErrors(errors)}
      />
      <AutostartField
        id={field("autostart")}
        checked={settings.autostart}
        onChange={(autostart) => onChange({ autostart })}
        gap={gap}
        error={errors.autostart}
      />
      <ServerTimezoneField
        id={field("timezone")}
        value={settings.timezone}
        onChange={(timezone) => onChange({ timezone })}
        gap={gap}
        error={errors.timezone}
      />
      <NetworkModeField
        id={field("network")}
        value={settings.mode}
        networkName={settings.networkName}
        onChange={(mode, networkName) => onChange({ mode, networkName })}
        options={networkModes({ node, mayAllocate })}
        networks={node?.custom_networks}
        nodeDefault={
          standardName === undefined
            ? t`The default of the node`
            : t`The default of the node (currently ${standardName})`
        }
        error={errors.network_mode}
        networkError={errors.network_name}
      />
      <CheckRow
        id={field("force_outgoing_ip")}
        label={t`Force the outgoing IP`}
        hint={
          forceRefused === "rootless"
            ? t`Not available on this node, because its Docker runs without root rights.`
            : forceRefused === "mode"
              ? t`Not available with this network mode.`
              : !takesPort
                ? t`Needs a chosen node and a host port, because the address comes from that port.`
                : t`Traffic from the server leaves the node from the address of its host port. That has to be a concrete address, not loopback.`
        }
        checked={settings.forceOutgoingIp && forceRefused === undefined && takesPort}
        disabled={forceRefused !== undefined || !takesPort}
        onChange={(forceOutgoingIp) => onChange({ forceOutgoingIp })}
        error={errors.force_outgoing_ip}
      />
    </>
  );
}
