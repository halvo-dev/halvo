import { useLingui } from "@lingui/react/macro";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import type { Node } from "@/lib/api";

const STATE: Record<Node["status"], MapState> = {
  online: "running",
  offline: "error",
  pending_enrollment: "starting",
};

/** A node's state as the state pill every list and header uses. */
export function NodeStatusBadge({ status }: { status: Node["status"] }) {
  const { t } = useLingui();
  const label =
    status === "online" ? t`Online` : status === "offline" ? t`Offline` : t`Waiting for enrollment`;
  return (
    <StateLabel variant="pill" state={STATE[status]} data-status={status}>
      {label}
    </StateLabel>
  );
}
