// TASK-0597 AC-02 (SPEC-0013 D1, SPEC-0017 D3 to D5): the choice of a network
// mode, shared by the startup tab, the create form and the node's defaults. It
// lists what the node allows, says what host and custom mean for the
// separation of servers, and names the reason for every mode it leaves out.
import { Trans, useLingui } from "@lingui/react/macro";
import type { ReactNode } from "react";
import { Label } from "@/components/ui/label";
import type {
  ModeOptions,
  ModeRefusal,
  NetworkMode,
  NodeCustomNetwork,
} from "@/features/admin-servers/lifecycle-model";
import { checkboxClass, selectClass } from "@/features/eggs/form-fields";
import { cn } from "@/lib/utils";

/** The daemon's local options, shown as text to the node's operator. */
const HOST_FLAG = "--allow-host-network";
const CUSTOM_FLAG = "--custom-network";

export function useNetworkModeName() {
  const { t } = useLingui();
  return (mode: NetworkMode): string => {
    switch (mode) {
      case "bridge":
        return t`Bridge`;
      case "macvlan":
        return t`Macvlan`;
      case "host":
        return t`Host`;
      case "custom":
        return t`Custom network`;
    }
  };
}

function useModeTexts() {
  const { t } = useLingui();
  return (mode: NetworkMode): { label: string; hint?: string } => {
    switch (mode) {
      case "bridge":
        return { label: t`Bridge: ports on the node's address (default)` };
      case "macvlan":
        return { label: t`Macvlan: an own IPv4 address on the node's LAN` };
      case "host":
        return {
          label: t`Host: the network of the node itself`,
          hint: t`Less separation: the server sees the network connections of the node and can take any of its free ports.`,
        };
      case "custom":
        return {
          label: t`Custom: a Docker network of the node`,
          hint: t`Less separation: the server and every other container in this network reach each other.`,
        };
    }
  };
}

function useRefusalText() {
  const { t } = useLingui();
  return (reason: ModeRefusal): string => {
    switch (reason) {
      case "no_permission":
        return t`you need the permission to change the allocations of servers.`;
      case "node_unknown":
        return t`it depends on the node, which is not chosen or which you may not see.`;
      case "node_outdated":
        return t`the node has not reported that it allows this. Update its daemon.`;
      case "rootless":
        return t`Docker runs without root rights on this node.`;
      case "no_macvlan_pool":
        return t`the node has no macvlan pool. Set it up on the node's Ports tab.`;
      case "host_not_allowed":
        return t`the operator of the node has to allow it with ${HOST_FLAG}.`;
      case "no_custom_network":
        return t`the operator of the node has to allow a network with ${CUSTOM_FLAG}.`;
    }
  };
}

export function NetworkModeField({
  id,
  legend,
  value,
  networkName,
  onChange,
  options,
  networks,
  nodeDefault,
  locked,
  networkLocked,
  hint,
  error,
  networkError,
  children,
}: {
  id: string;
  legend?: string;
  /** "node" follows the node; only where `nodeDefault` names that choice. */
  value: NetworkMode | "node";
  networkName: string;
  onChange: (mode: NetworkMode | "node", networkName: string) => void;
  options: ModeOptions;
  networks: readonly NodeCustomNetwork[] | null | undefined;
  /** The label of the choice to follow the node. */
  nodeDefault?: string;
  /** Only the current mode can stay chosen (a running server, no permission). */
  locked?: boolean;
  /** The network of the mode custom cannot be changed. */
  networkLocked?: boolean;
  hint?: ReactNode;
  error?: string | undefined;
  networkError?: string | undefined;
  children?: ReactNode;
}) {
  const { t } = useLingui();
  const texts = useModeTexts();
  const names = useNetworkModeName();
  const refusalText = useRefusalText();
  const known = networks ?? [];
  const described = [
    hint !== undefined ? `${id}-hint` : undefined,
    error !== undefined ? `${id}-error` : undefined,
  ].filter((entry) => entry !== undefined);
  const choices: { mode: NetworkMode | "node"; label: string; hint?: string }[] = [
    ...(nodeDefault !== undefined ? [{ mode: "node" as const, label: nodeDefault }] : []),
    ...options.offered.map((mode) => ({ mode, ...texts(mode) })),
  ];
  // A stored network the node no longer allows stays visible as what it is.
  const missing = networkName !== "" && !known.some((network) => network.name === networkName);

  return (
    <fieldset
      className="flex min-w-0 flex-col gap-3"
      aria-describedby={described.length > 0 ? described.join(" ") : undefined}
      data-network-mode={value}
    >
      <legend className="mb-3 text-sm leading-none font-medium">{legend ?? t`Network mode`}</legend>
      {choices.map((choice) => {
        const optionId = `${id}-${choice.mode}`;
        return (
          <div key={choice.mode} className="flex min-w-0 items-start gap-2 text-sm">
            <input
              id={optionId}
              type="radio"
              name={`${id}-mode`}
              value={choice.mode}
              className={cn(checkboxClass, "mt-0.5")}
              checked={value === choice.mode}
              disabled={locked === true && value !== choice.mode}
              aria-disabled={locked === true ? true : undefined}
              onChange={() =>
                onChange(
                  choice.mode,
                  choice.mode === "custom" ? networkName || (known[0]?.name ?? "") : networkName,
                )
              }
              aria-invalid={error !== undefined && value === choice.mode}
              aria-describedby={choice.hint !== undefined ? `${optionId}-hint` : undefined}
            />
            <div className="flex min-w-0 flex-col gap-1">
              <label htmlFor={optionId} className="leading-snug break-words">
                {choice.label}
              </label>
              {choice.hint !== undefined && (
                <p id={`${optionId}-hint`} className="break-words text-muted-foreground">
                  {choice.hint}
                </p>
              )}
              {choice.mode === "custom" && value === "custom" && (
                <div className="mt-1 flex min-w-0 flex-col gap-2">
                  <Label htmlFor={`${id}-network`}>{t`Network`}</Label>
                  <select
                    id={`${id}-network`}
                    className={selectClass}
                    value={networkName}
                    disabled={locked === true || networkLocked === true}
                    onChange={(event) => onChange("custom", event.currentTarget.value)}
                    aria-invalid={networkError !== undefined}
                    aria-describedby={
                      networkError !== undefined ? `${id}-network-error` : undefined
                    }
                  >
                    {missing && (
                      <option value={networkName}>
                        {t`${networkName} (no longer allowed by the node)`}
                      </option>
                    )}
                    {known.map((network) => (
                      <option key={network.name} value={network.name}>
                        {`${network.name} (${network.driver})`}
                      </option>
                    ))}
                  </select>
                  {networkError !== undefined && (
                    <p id={`${id}-network-error`} className="text-sm break-words text-destructive">
                      {networkError}
                    </p>
                  )}
                </div>
              )}
            </div>
          </div>
        );
      })}
      {options.refused.length > 0 && (
        <div className="flex min-w-0 flex-col gap-1 text-sm text-muted-foreground">
          <p>
            <Trans>Not offered here:</Trans>
          </p>
          <ul className="flex list-disc flex-col gap-1 ps-5" data-refused-modes="">
            {options.refused.map(({ mode, reason }) => {
              const name = names(mode);
              const why = refusalText(reason);
              return (
                <li key={mode} className="break-words">
                  {t`${name}: ${why}`}
                </li>
              );
            })}
          </ul>
        </div>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
      {hint !== undefined && (
        <p id={`${id}-hint`} className="text-sm break-words text-muted-foreground">
          {hint}
        </p>
      )}
      {children}
    </fieldset>
  );
}
