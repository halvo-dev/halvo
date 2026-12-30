// TASK-0597 AC-02 (SPEC-0017 D2, D5): what every server of the node without a
// value of its own uses: the crash settings and the network mode. The panel
// keeps both; the node is not asked. Host, custom and the name of a network
// need admin.servers.allocations on this node in addition (S-01).
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { SettingsToggle } from "@/components/layout/settings-layout";
import { Input } from "@/components/ui/input";
import {
  BUILT_IN_CRASH,
  CRASH_BOUNDS,
  type CrashNumberField,
  type NetworkMode,
  networkModes,
  nodeCrashDefaults,
  nodeGap,
  wholeNumber,
} from "@/features/admin-servers/lifecycle-model";
import { NetworkModeField } from "@/features/admin-servers/network-mode";
import { NodeGapNote } from "@/features/nodes/locked-fields";
import { useMayManageNode } from "@/features/nodes/node-access";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { nodeKeys } from "@/features/nodes/node-queries";
import {
  FieldRow,
  numberFieldClass,
  plainRowClass,
  SaveFooter,
  settingsFormClass,
} from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, type NodeSettings, type Schemas, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";
import { canPerform } from "@/lib/permissions";
import { problemMessage } from "@/lib/problem-messages";
import { useCurrentUser } from "@/lib/session";

type SwitchField = "enabled" | "clean_exit_is_crash";
type Field = CrashNumberField | "network_mode" | "network_name";
type Errors = Partial<Record<Field, string>>;

const NUMBERS: readonly CrashNumberField[] = ["lock_seconds", "excerpt_lines"];
const SWITCHES: readonly SwitchField[] = ["enabled", "clean_exit_is_crash"];

interface Draft {
  enabled: boolean;
  clean_exit_is_crash: boolean;
  lock_seconds: string;
  excerpt_lines: string;
  mode: NetworkMode;
  networkName: string;
}

function draftOf(settings: NodeSettings | undefined): Draft {
  const crash = nodeCrashDefaults(settings) ?? BUILT_IN_CRASH;
  return {
    enabled: crash.enabled,
    clean_exit_is_crash: crash.clean_exit_is_crash,
    lock_seconds: String(crash.lock_seconds),
    excerpt_lines: String(crash.excerpt_lines),
    mode: settings?.default_network?.mode ?? "bridge",
    networkName: settings?.default_network?.network_name ?? "",
  };
}

export function NodeServerDefaultsForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const user = useCurrentUser();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const stored = draftOf(node.settings);
  const gap = nodeGap(node);
  const [draft, setDraft] = useState(stored);
  const [errors, setErrors] = useState<Errors>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const [focusRequest, setFocusRequest] = useState(0);
  const editable = useMayManageNode(node.id);
  const mayAllocate = canPerform(user, "admin.servers.allocations", { nodeId: node.id });
  const crashChanged =
    SWITCHES.some((field) => draft[field] !== stored[field]) ||
    NUMBERS.some((field) => draft[field].trim() !== stored[field]);
  const networkChanged =
    draft.mode !== stored.mode ||
    (draft.mode === "custom" && draft.networkName !== stored.networkName);
  useNodeDraft((crashChanged || networkChanged) && !pending);
  useEffect(() => {
    if (focusRequest === 0) return;
    formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [focusRequest]);
  const n = (value: number) => new Intl.NumberFormat(i18n.locale).format(value);
  const edit = (change: Partial<Draft>) => setDraft((current) => ({ ...current, ...change }));

  const switchText: Record<SwitchField, { label: string; hint: string }> = {
    enabled: {
      label: t`Restart after a crash`,
      hint: t`Off: the server stays offline after a crash.`,
    },
    clean_exit_is_crash: {
      label: t`Exit code 0 counts as a crash`,
      hint: t`Stops requested through Halvo are never crashes.`,
    },
  };
  const numberText: Record<CrashNumberField, { label: string; hint: string }> = {
    lock_seconds: {
      label: t`Seconds between two crashes`,
      hint: t`A second crash within this time ends the restarts until someone starts the server. 0: Halvo always restarts the server, after a pause of up to 60 seconds.`,
    },
    excerpt_lines: {
      label: t`Console lines after a crash`,
      hint: t`Halvo repeats this many last lines in the server's console, 0 to 50.`,
    },
  };

  function rangeError(field: CrashNumberField): string {
    const { min, max } = CRASH_BOUNDS[field];
    return t`Enter a whole number from ${n(min)} to ${n(max)}.`;
  }
  function showErrors(next: Errors) {
    setErrors(next);
    setFocusRequest((count) => count + 1);
  }

  function showFailure(error: unknown) {
    if (!(error instanceof ApiError)) {
      setFormError(failureText(i18n, error, t`The settings could not be saved. Try again.`));
      return;
    }
    if (error.code === "feature_unavailable") {
      setFormError(
        t`The node's daemon is too old for these settings. Update the node and try again; nothing was saved.`,
      );
      return;
    }
    if (error.code === "macvlan_unavailable" || error.code === "network_mode_unavailable") {
      showErrors({ network_mode: problemMessage(i18n, error.code) });
      return;
    }
    const mapped: Errors = {};
    let unmapped = error.fieldErrors.length === 0;
    for (const { pointer } of error.fieldErrors) {
      const number = NUMBERS.find((field) => pointer === `/crash_defaults/${field}`);
      if (number !== undefined) mapped[number] = rangeError(number);
      else if (pointer === "/default_network/network_name") {
        mapped.network_name = t`The node does not allow this network.`;
      } else if (pointer.startsWith("/default_network")) {
        mapped.network_mode = t`The node does not allow this network mode.`;
      } else unmapped = true;
    }
    if (Object.keys(mapped).length > 0) showErrors(mapped);
    if (unmapped) {
      setFormError(failureText(i18n, error, t`The settings could not be saved. Try again.`));
    }
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !editable) return;
    setStatus("");
    setFormError(undefined);
    const lock = wholeNumber(draft.lock_seconds, CRASH_BOUNDS.lock_seconds);
    const excerpt = wholeNumber(draft.excerpt_lines, CRASH_BOUNDS.excerpt_lines);
    if (lock === undefined || excerpt === undefined) {
      showErrors({
        ...(lock === undefined ? { lock_seconds: rangeError("lock_seconds") } : {}),
        ...(excerpt === undefined ? { excerpt_lines: rangeError("excerpt_lines") } : {}),
      });
      return;
    }
    setErrors({});
    const changes: Partial<Schemas["NodeSettingsUpdate"]> = {
      ...(crashChanged
        ? {
            crash_defaults: {
              enabled: draft.enabled,
              clean_exit_is_crash: draft.clean_exit_is_crash,
              lock_seconds: lock,
              excerpt_lines: excerpt,
            },
          }
        : {}),
      ...(networkChanged
        ? {
            default_network: {
              mode: draft.mode,
              ...(draft.mode === "custom" ? { network_name: draft.networkName } : {}),
            },
          }
        : {}),
    };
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
        setDraft(draftOf(updated.settings));
        setStatus(t`The settings were saved.`);
      },
      { onError: showFailure, onSettled: () => setPending(false) },
    );
  }

  return (
    <form
      ref={formRef}
      noValidate
      onSubmit={(event) => void submit(event)}
      className={settingsFormClass}
      data-node-server-defaults=""
    >
      {SWITCHES.map((field) => (
        <FieldRow
          key={field}
          fieldId={`${id}-${field}`}
          label={switchText[field].label}
          hint={switchText[field].hint}
          toggle={
            <SettingsToggle
              id={`${id}-${field}`}
              name={field}
              checked={draft[field]}
              disabled={!editable}
              onChange={(event) => edit({ [field]: event.currentTarget.checked })}
              aria-describedby={`${id}-${field}-hint`}
            />
          }
        />
      ))}
      {NUMBERS.map((field) => (
        <FieldRow
          key={field}
          fieldId={`${id}-${field}`}
          label={numberText[field].label}
          hint={numberText[field].hint}
          error={errors[field]}
        >
          <Input
            id={`${id}-${field}`}
            name={field}
            inputMode="numeric"
            value={draft[field]}
            onChange={(event) => edit({ [field]: event.currentTarget.value })}
            // A value stored before the node went back to an older version can still go.
            readOnly={
              !editable || (gap !== undefined && stored[field] === String(BUILT_IN_CRASH[field]))
            }
            autoComplete="off"
            className={numberFieldClass}
            aria-invalid={errors[field] !== undefined}
            aria-describedby={`${id}-${field}-hint${gap !== undefined ? ` ${id}-${field}-gap` : ""}${errors[field] !== undefined ? ` ${id}-${field}-error` : ""}`}
          />
          {gap !== undefined && <NodeGapNote id={`${id}-${field}-gap`} field={field} gap={gap} />}
        </FieldRow>
      ))}
      <div className={plainRowClass}>
        <NetworkModeField
          id={`${id}-network`}
          legend={t`Network mode of new servers`}
          value={draft.mode}
          networkName={draft.networkName}
          onChange={(mode, networkName) => {
            if (mode !== "node") edit({ mode, networkName });
          }}
          options={networkModes({ node, mayAllocate, current: stored.mode })}
          networks={node.custom_networks}
          locked={!editable}
          networkLocked={!mayAllocate}
          error={errors.network_mode}
          networkError={errors.network_name}
        />
      </div>
      {editable && (
        <SaveFooter
          label={<Trans>Save server defaults</Trans>}
          pending={pending}
          error={formError}
          note={
            <Trans>
              Crash settings apply to every server of this node without its own value. The network
              mode applies to servers created from now on.
            </Trans>
          }
        >
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}
