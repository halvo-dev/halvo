// TASK-0596 (F2-AO-04): addresses of the node that it cannot report itself, for
// example the public one behind NAT. They are suggestions for new ports and for
// the daemon's listeners, nothing else; the node is not changed.
import { Trans, useLingui } from "@lingui/react/macro";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useId, useRef, useState } from "react";
import { Mono } from "@/features/admin/admin-ui";
import { canonicalIp } from "@/features/allocations/ports";
import { textareaClass } from "@/features/eggs/form-fields";
import { useMayManageNode } from "@/features/nodes/node-access";
import { isRefused } from "@/features/nodes/node-container-model";
import { useNodeDraft } from "@/features/nodes/node-drafts";
import { nodeKeys } from "@/features/nodes/node-queries";
import { FieldRow, SaveFooter, settingsFormClass } from "@/features/nodes/node-settings-ui";
import { ApiError, api, type Node, unwrap } from "@/lib/api";
import { attempt } from "@/lib/attempt";
import { failureText } from "@/lib/form-errors";

/** The contract's bound of `advertised_ips`. */
export const ADVERTISED_MAX = 32;

export type AddressProblem = {
  kind: "invalid" | "refused" | "duplicate" | "too_many";
  value: string;
};

/** Reads the addresses, separated by lines, spaces or commas. */
export function parseAddresses(text: string): { ips: string[]; problem?: AddressProblem } {
  const ips: string[] = [];
  for (const value of text.split(/[\s,]+/)) {
    if (value === "") continue;
    const ip = canonicalIp(value);
    if (ip === undefined) return { ips, problem: { kind: "invalid", value } };
    if (isRefused(ip)) return { ips, problem: { kind: "refused", value } };
    if (ips.includes(ip)) return { ips, problem: { kind: "duplicate", value } };
    ips.push(ip);
  }
  if (ips.length > ADVERTISED_MAX) return { ips, problem: { kind: "too_many", value: "" } };
  return { ips };
}

export function NodeAddressesForm({ node }: { node: Node }) {
  const { t, i18n } = useLingui();
  const id = useId();
  const queryClient = useQueryClient();
  const editable = useMayManageNode(node.id);
  const stored = (node.advertised_ips ?? []).join("\n");
  const [value, setValue] = useState(stored);
  const [fieldError, setFieldError] = useState<string | undefined>(undefined);
  const [formError, setFormError] = useState<string | undefined>(undefined);
  const [status, setStatus] = useState("");
  const [pending, setPending] = useState(false);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  useNodeDraft(value !== stored && !pending);
  const reported = node.interface_addresses ?? null;

  function problemText({ kind, value: bad }: AddressProblem): string {
    switch (kind) {
      case "invalid":
        return t`${bad} is not an IPv4 or IPv6 address.`;
      case "refused":
        return t`${bad} cannot be used: enter an address others can reach, not a loopback, link-local, multicast or unspecified one.`;
      case "duplicate":
        return t`${bad} is listed twice.`;
      case "too_many":
        return t`Enter at most ${ADVERTISED_MAX} addresses.`;
    }
  }

  function refuse(text: string) {
    setFieldError(text);
    inputRef.current?.focus();
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (pending || !editable) return;
    setStatus("");
    setFormError(undefined);
    const { ips, problem } = parseAddresses(value);
    if (problem !== undefined) {
      refuse(problemText(problem));
      return;
    }
    setFieldError(undefined);
    if (ips.join("\n") === stored) {
      setValue(stored);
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
              advertised_ips: ips,
            },
          }),
        );
        queryClient.setQueryData([...nodeKeys.detail(node.id), "resources"], updated);
        setValue((updated.advertised_ips ?? ips).join("\n"));
        setStatus(t`The addresses were saved.`);
      },
      {
        onError: (error) => {
          const refused =
            error instanceof ApiError
              ? error.fieldErrors.find(({ pointer }) => pointer.startsWith("/advertised_ips"))
              : undefined;
          if (refused === undefined) {
            setFormError(failureText(i18n, error, t`The addresses could not be saved. Try again.`));
            return;
          }
          const index = Number(refused.pointer.split("/")[2] ?? Number.NaN);
          const bad = ips[index];
          refuse(
            bad === undefined
              ? t`The panel refused an address. Enter addresses others can reach, each one once.`
              : problemText({ kind: "refused", value: bad }),
          );
        },
        onSettled: () => setPending(false),
      },
    );
  }

  return (
    <form
      noValidate
      className={settingsFormClass}
      onSubmit={(event) => void submit(event)}
      data-node-addresses=""
    >
      <FieldRow
        fieldId={`${id}-ips`}
        label={t`Further addresses`}
        hint={
          <Trans>
            Addresses the node does not know itself, for example the public one behind NAT, one per
            line. They are offered when you create ports.
          </Trans>
        }
        error={fieldError}
      >
        <textarea
          ref={inputRef}
          id={`${id}-ips`}
          name="advertised_ips"
          rows={2}
          value={value}
          onChange={(event) => setValue(event.currentTarget.value)}
          readOnly={!editable}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          translate="no"
          className={`${textareaClass} min-h-18 font-mono`}
          aria-invalid={fieldError !== undefined}
          aria-describedby={`${id}-ips-hint${fieldError !== undefined ? ` ${id}-ips-error` : ""}`}
        />
        <p className="text-sm break-words text-muted-foreground" data-reported-addresses="">
          {reported === null ? (
            <Trans>The node does not report its own addresses yet.</Trans>
          ) : reported.length === 0 ? (
            <Trans>The node reports no address of its own.</Trans>
          ) : (
            <Trans>
              Reported by the node: <Mono>{reported.map((entry) => entry.address).join(", ")}</Mono>
            </Trans>
          )}
        </p>
      </FieldRow>
      {editable && (
        <SaveFooter label={<Trans>Save addresses</Trans>} pending={pending} error={formError}>
          <p role="status" className="text-sm empty:sr-only">
            {status}
          </p>
        </SaveFooter>
      )}
    </form>
  );
}
