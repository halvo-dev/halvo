// TASK-0596 (F2-AO-04): the address of new ports with the node's addresses as
// suggestions. The text is free, also for a CIDR, a host name or an address the
// node did not report. An address that already has ports says so, in the list and
// under the field.
import { useLingui } from "@lingui/react/macro";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode, RefObject } from "react";
import {
  nodeAddressSuggestions,
  portsPerAddressQuery,
  portsText,
} from "@/features/allocations/node-addresses";
import { canonicalIp } from "@/features/allocations/ports";
import { SuggestInput } from "@/features/nodes/suggest-input";
import type { Node } from "@/lib/api";

export function AddressField({
  id,
  name,
  node,
  value,
  onChange,
  inputRef,
  hint,
  error,
  exclude,
}: {
  id: string;
  name: string;
  node: Node;
  value: string;
  onChange: (value: string) => void;
  inputRef: RefObject<HTMLInputElement | null>;
  hint?: ReactNode;
  error: string | undefined;
  /** An address that is no choice here. */
  exclude?: string;
}) {
  const { t, i18n } = useLingui();
  // The field is mounted only while its dialog is open.
  const used = useQuery(portsPerAddressQuery(node.id)).data;
  const suggestions = nodeAddressSuggestions(node, i18n, used).filter(
    (entry) => entry.value !== exclude,
  );
  const ip = canonicalIp(value);
  const ports = ip === undefined || ip === exclude ? 0 : (used?.get(ip) ?? 0);
  const unreported = (node.interface_addresses ?? null) === null;
  // With an error, the note about the missing suggestions is not read out again.
  const describedBy = [
    ...(hint !== undefined || ports > 0 ? [`${id}-hint`] : []),
    ...(error !== undefined ? [`${id}-error`] : unreported ? [`${id}-unreported`] : []),
  ];
  return (
    <>
      <SuggestInput
        id={id}
        name={name}
        inputRef={inputRef}
        value={value}
        onChange={onChange}
        suggestions={suggestions}
        triggerLabel={t`Show the addresses of the node`}
        maxLength={253}
        aria-invalid={error !== undefined}
        aria-describedby={describedBy.join(" ")}
      />
      <div
        id={`${id}-hint`}
        className="flex flex-col gap-1 text-sm break-words text-muted-foreground empty:hidden"
      >
        {hint !== undefined && <p>{hint}</p>}
        {ip !== undefined && ports > 0 && (
          <p className="font-medium text-foreground" data-address-used="">
            {ip}: {portsText(i18n, ports)}
          </p>
        )}
      </div>
      {unreported && (
        <p
          id={`${id}-unreported`}
          className="text-sm break-words text-muted-foreground"
          data-addresses="unreported"
        >
          {t`The node does not report its addresses yet; type one.`}
        </p>
      )}
      {error !== undefined && (
        <p id={`${id}-error`} className="text-sm break-words text-destructive">
          {error}
        </p>
      )}
    </>
  );
}
