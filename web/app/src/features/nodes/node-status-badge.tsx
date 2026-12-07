import { useLingui } from "@lingui/react/macro";
import { Badge } from "@/components/ui/badge";
import type { Node } from "@/lib/api";

export function NodeStatusBadge({ status }: { status: Node["status"] }) {
  const { t } = useLingui();
  const label =
    status === "online" ? t`Online` : status === "offline" ? t`Offline` : t`Waiting for enrollment`;
  return (
    <Badge
      data-status={status}
      tone={status === "online" ? "success" : status === "offline" ? "danger" : "warning"}
      dot
      pulse={status !== "online" && status !== "offline"}
    >
      {label}
    </Badge>
  );
}
