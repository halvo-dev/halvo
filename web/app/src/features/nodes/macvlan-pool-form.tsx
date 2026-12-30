// SPEC-0013 D1, D28, D32 (TASK-0125, D-DOCK-06): the macvlan pool of a node.
// Macvlan is opt-in on two sides: the daemon must run with
// `--macvlan-parent` (the panel cannot enable it, T-P04) and an admin sets
// the pool here. IPv4 only in v1 (D32(2)). The panel checks every value again,
// and refuses changes that would strand an address in use.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { CircleAlertIcon, InfoIcon } from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { PreviewSection } from "@/features/eggs/egg-preview";
import {
  type PoolDraft,
  type PoolField,
  type PoolProblem,
  parseIpv4Cidr,
  rangeSize,
  validatePool,
} from "@/features/nodes/macvlan-model";
import { useMayManageNode } from "@/features/nodes/node-access";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { nodeKeys } from "@/features/nodes/node-queries";
import { runsRootless } from "@/features/nodes/node-rootless";
import { ApiError, api, type Node, type Schemas, unwrap } from "@/lib/api";
import { failureText } from "@/lib/form-errors";

const FIELDS: readonly PoolField[] = ["subnet", "gateway", "ip_range"];

type Pool = Schemas["MacvlanPool"];

function draftOf(pool: Pool | null | undefined): PoolDraft {
  return {
    subnet: pool?.subnet ?? "",
    gateway: pool?.gateway ?? "",
    ip_range: pool?.ip_range ?? "",
  };
}

/** The settings body with every scalar kept (null) and only the pool changed. */
function poolBody(pool: Pool | null): Schemas["NodeSettingsUpdate"] {
  return {
    disk_overallocation_percent: null,
    memory_overallocation_percent: null,
    reserved_shared_cores: null,
    memory_reserve_mib: null,
    macvlan: { pool },
  };
}

export function MacvlanPoolForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const formRef = useRef<HTMLFormElement>(null);
  const current = node.settings?.macvlan ?? null;
  const locked = node.remote_settings_locked_fields?.includes("macvlan") === true;
  const [draft, setDraft] = useState<PoolDraft>(() => draftOf(current));
  const [errors, setErrors] = useState<Partial<Record<PoolField, string>>>({});
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState<"none" | "saved" | "removed">("none");
  const [pending, setPending] = useState(false);
  const [confirmRemove, setConfirmRemove] = useState(false);
  const editable = useMayManageNode(node.id);
  const rootless = runsRootless(node);
  // A rootless node has no use for a pool; one from before can still be removed.
  const showForm = !rootless || current !== null;
  const stored = draftOf(current);
  useNodeDraft(FIELDS.some((field) => draft[field] !== stored[field]) && !pending);

  function label(field: PoolField): string {
    switch (field) {
      case "subnet":
        return t`Subnet`;
      case "gateway":
        return t`Gateway`;
      case "ip_range":
        return t`Address range for servers`;
    }
  }

  function hint(field: PoolField): string {
    switch (field) {
      case "subnet":
        return t`The IPv4 network of the node's LAN in CIDR notation, for example 192.168.10.0/24 (prefix 8 to 30).`;
      case "gateway":
        return t`The LAN's router, inside the subnet and outside the address range.`;
      case "ip_range": {
        const parsed = parseIpv4Cidr(draft.ip_range.trim());
        const size =
          typeof parsed === "object"
            ? new Intl.NumberFormat(i18n.locale).format(rangeSize(parsed))
            : undefined;
        return size === undefined
          ? t`A CIDR block inside the subnet, for example 192.168.10.128/25. Keep it out of your DHCP range.`
          : t`A CIDR block inside the subnet (${size} addresses). Keep it out of your DHCP range.`;
      }
    }
  }

  function problemText(problem: PoolProblem): string {
    switch (problem) {
      case "required":
        return t`Enter a value.`;
      case "subnet_format":
        return t`Enter an IPv4 network such as 192.168.10.0/24.`;
      case "subnet_prefix":
        return t`The prefix length must be from 8 to 30.`;
      case "subnet_not_canonical":
        return t`Enter the network address itself, with all host bits zero (for example 192.168.10.0/24).`;
      case "gateway_format":
        return t`Enter an IPv4 address such as 192.168.10.1.`;
      case "gateway_outside_subnet":
        return t`The gateway must be inside the subnet.`;
      case "gateway_in_range":
        return t`The gateway must not be inside the address range for servers.`;
      case "range_format":
        return t`Enter an IPv4 CIDR block such as 192.168.10.128/25.`;
      case "range_not_canonical":
        return t`Enter the block's first address, with all host bits zero.`;
      case "range_outside_subnet":
        return t`The address range must lie inside the subnet.`;
    }
  }

  function focusFirstError() {
    queueMicrotask(() =>
      formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus(),
    );
  }

  function serverError(error: unknown): void {
    if (!(error instanceof ApiError)) {
      setFormError(t`The pool could not be saved. Check your connection and try again.`);
      return;
    }
    if (error.code === "validation_failed" && error.fieldErrors.length > 0) {
      const mapped: Partial<Record<PoolField, string>> = {};
      let unmapped = false;
      for (const fieldError of error.fieldErrors) {
        const field = FIELDS.find((name) => fieldError.pointer === `/macvlan/pool/${name}`);
        if (field === undefined) unmapped = true;
        else mapped[field] = t`The panel did not accept this value.`;
      }
      setErrors(mapped);
      if (unmapped || Object.keys(mapped).length === 0) {
        setFormError(failureText(i18n, error, t`The pool could not be saved. Try again.`));
      }
      focusFirstError();
      return;
    }
    switch (error.code) {
      case "allocation_in_use":
        setFormError(
          t`Servers use addresses that the new pool would not contain, or a macvlan server of this node is running while the subnet or gateway change. Stop those servers or keep their addresses in the range.`,
        );
        return;
      case "allocation_conflict":
        setFormError(
          t`The address range contains the address of a port allocation, a host address of the node or the panel's address. Choose another range.`,
        );
        return;
      default:
        setFormError(failureText(i18n, error, t`The pool could not be saved. Try again.`));
    }
  }

  async function send(pool: Pool | null): Promise<boolean> {
    setPending(true);
    setFormError(undefined);
    setStatus("none");
    try {
      const updated = await unwrap(
        api.PATCH("/api/application/nodes/{node_id}", {
          params: { path: { node_id: node.id } },
          body: poolBody(pool),
        }),
      );
      queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
      void queryClient.invalidateQueries({ queryKey: nodeKeys.detail(node.id) });
      setDraft(draftOf(updated.settings?.macvlan ?? pool));
      setStatus(pool === null ? "removed" : "saved");
      return true;
    } catch (error) {
      serverError(error);
      return false;
    } finally {
      setPending(false);
    }
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (pending || !editable) return;
    const problems = validatePool(draft);
    const next: Partial<Record<PoolField, string>> = {};
    for (const field of FIELDS) {
      const problem = problems[field];
      if (problem !== undefined) next[field] = problemText(problem);
    }
    setErrors(next);
    setStatus("none");
    if (Object.keys(next).length > 0) {
      setFormError(undefined);
      focusFirstError();
      return;
    }
    const pool: Pool = {
      subnet: draft.subnet.trim(),
      gateway: draft.gateway.trim(),
      ip_range: draft.ip_range.trim(),
    };
    if (
      current !== null &&
      pool.subnet === current.subnet &&
      pool.gateway === current.gateway &&
      pool.ip_range === current.ip_range
    ) {
      setFormError(t`Nothing was changed.`);
      return;
    }
    await send(pool);
  }

  // Nothing to read without a pool, and nothing to set up without the permission.
  if (!editable && current === null) return null;
  return (
    <PreviewSection title={t`Macvlan network`}>
      <div className="flex max-w-3xl flex-col gap-4">
        <p className="text-sm break-words text-muted-foreground">
          {rootless ? (
            <Trans>
              Macvlan is not available on this node, because its Docker runs without root rights.
            </Trans>
          ) : (
            <Trans>
              In macvlan mode a server gets its own IPv4 address on the node's LAN instead of ports
              on the node's address. The daemon must be started with a macvlan parent interface as
              well; without it, macvlan servers do not start.
            </Trans>
          )}
        </p>
        {locked && showForm && (
          <Alert>
            <InfoIcon aria-hidden="true" />
            <AlertDescription>
              <Trans>
                This node manages its network settings itself, so the pool cannot be changed here.
              </Trans>
            </AlertDescription>
          </Alert>
        )}
        {formError !== undefined && (
          <Alert variant="destructive">
            <CircleAlertIcon aria-hidden="true" />
            <AlertDescription data-failure="macvlan-pool">{formError}</AlertDescription>
          </Alert>
        )}
        {showForm && (
          <form
            ref={formRef}
            noValidate
            onSubmit={(event) => void handleSubmit(event)}
            className="flex flex-col gap-4"
            aria-label={t`Macvlan pool`}
          >
            <div className="grid gap-4 sm:grid-cols-3">
              {FIELDS.map((field) => {
                const fieldId = `${id}-${field}`;
                const error = errors[field];
                return (
                  <div key={field} className="flex min-w-0 flex-col gap-2">
                    <Label htmlFor={fieldId} className="leading-snug">
                      {label(field)}
                    </Label>
                    <Input
                      id={fieldId}
                      name={field}
                      value={draft[field]}
                      onChange={(event) => {
                        const value = event.currentTarget.value;
                        setDraft((previous) => ({ ...previous, [field]: value }));
                      }}
                      disabled={locked || !editable}
                      inputMode="decimal"
                      autoComplete="off"
                      spellCheck={false}
                      className="h-10 font-mono"
                      aria-invalid={error !== undefined}
                      aria-describedby={`${fieldId}-hint${error !== undefined ? ` ${fieldId}-error` : ""}`}
                    />
                    <p id={`${fieldId}-hint`} className="text-sm break-words text-muted-foreground">
                      {hint(field)}
                    </p>
                    {error !== undefined && (
                      <p id={`${fieldId}-error`} className="text-sm break-words text-destructive">
                        {error}
                      </p>
                    )}
                  </div>
                );
              })}
            </div>
            {!locked && editable && (
              <div className="flex flex-wrap gap-3">
                <Button
                  size="wrap"
                  type="submit"
                  variant="outline"
                  aria-busy={pending}
                  aria-disabled={pending}
                >
                  {pending ? (
                    <Trans>Saving…</Trans>
                  ) : current === null ? (
                    <Trans>Set up the pool</Trans>
                  ) : (
                    <Trans>Save the pool</Trans>
                  )}
                </Button>
                {current !== null && (
                  <Button
                    size="wrap"
                    type="button"
                    variant="destructive"
                    aria-busy={pending}
                    aria-disabled={pending}
                    onClick={() => {
                      if (!pending) setConfirmRemove(true);
                    }}
                  >
                    <Trans>Remove the pool</Trans>
                  </Button>
                )}
              </div>
            )}
          </form>
        )}
        <div role="status" className="text-sm">
          {status === "saved" && <Trans>The macvlan pool was saved.</Trans>}
          {status === "removed" && <Trans>The macvlan pool was removed.</Trans>}
        </div>
      </div>
      {/* The refusal (a server still uses an address) shows in the form's
          error line, next to the pool it is about; the dialog closes. */}
      <ConfirmDialog
        open={confirmRemove}
        onOpenChange={setConfirmRemove}
        title={t`Remove the macvlan pool?`}
        description={
          <Trans>
            New servers can no longer use macvlan on this node. The panel refuses the removal while
            a server still uses an address of the pool.
          </Trans>
        }
        confirmLabel={t`Remove the pool`}
        pendingLabel={t`Removing…`}
        destructive
        onConfirm={async () => {
          await send(null);
          return undefined;
        }}
      />
    </PreviewSection>
  );
}
