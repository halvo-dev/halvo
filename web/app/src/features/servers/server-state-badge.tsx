import { useLingui } from "@lingui/react/macro";
import { Badge, type BadgeTone } from "@/components/ui/badge";
import type { Server } from "@/lib/api";

type Tone = "neutral" | "busy" | "good" | "bad";

// DESIGN.md "Status": running = success, transitional = warning (pulsing dot),
// failed = danger, offline and unknown = neutral.
const toneBadge: Record<Tone, BadgeTone> = {
  neutral: "neutral",
  busy: "warning",
  good: "success",
  bad: "danger",
};

/** One badge for provisioning and runtime state; the two fields stay separate in the data (D2). */
export function ServerStateBadge({ server }: { server: Server }) {
  const { t } = useLingui();
  let label: string;
  let tone: Tone;
  if (server.provisioning === "pending") {
    label = t`Setting up`;
    tone = "busy";
  } else if (server.provisioning === "failed") {
    label = t`Setup failed`;
    tone = "bad";
  } else {
    switch (server.runtime_state) {
      case "running":
        label = t`Running`;
        tone = "good";
        break;
      case "starting":
        label = t`Starting`;
        tone = "busy";
        break;
      case "stopping":
        label = t`Stopping`;
        tone = "busy";
        break;
      case "offline":
        label = t`Offline`;
        tone = "neutral";
        break;
      case "unknown":
        label = t`State unknown`;
        tone = "neutral";
        break;
    }
  }
  return (
    <Badge
      data-state={server.provisioning === "ready" ? server.runtime_state : server.provisioning}
      tone={toneBadge[tone]}
      className="px-2.5 py-0.5 text-xs sm:text-sm"
      dot
      pulse={tone === "busy"}
    >
      {label}
    </Badge>
  );
}
