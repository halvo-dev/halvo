// SPEC-0014 D7, D59 (TASK-0137): under --no-remote-settings the node keeps
// its local values for the operator-tunable NodeSettings fields, and since
// NodeLink v1.13 also for a single one its operator set (SPEC-0017 D9). The
// panel answers a change of one with 409 remote_settings_disabled. Every form
// on the node page shows such a field read-only with the same note.
import { Trans } from "@lingui/react/macro";
import { LockIcon } from "lucide-react";
import type { Node } from "@/lib/api";

/** The fields the node keeps at its local values (empty until the node reported some). */
export function lockedFieldsOf(node: Node): ReadonlySet<string> {
  return new Set<string>(node.remote_settings_locked_fields ?? []);
}

/** The note under a locked field; its id goes into the input's aria-describedby. */
export function LockedNote({ id, field }: { id: string; field: string }) {
  return (
    <p id={id} className="flex items-start gap-1.5 text-sm font-medium" data-locked-field={field}>
      <LockIcon aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
      <Trans>Locked by the node's configuration.</Trans>
    </p>
  );
}
