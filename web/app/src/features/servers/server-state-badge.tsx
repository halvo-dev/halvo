import { StateLabel } from "@/components/ui/state-mark";
import { useServerState } from "@/features/servers/server-ui";
import type { Server } from "@/lib/api";

/**
 * Alpenglow: the one place of the server page that names the process state
 * (the console head names its connection, the history line the last exit). The
 * header gives installation its own pill beside it. A polite live region, so a
 * state that changes while the page is open is announced once. Not a second
 * `status` role: the tabs below have their own status lines.
 */
export function ServerStateBadge({ server }: { server: Server }) {
  const displayState = useServerState();
  const { state, label, value } = displayState({ ...server, install_state: "succeeded" });
  return (
    <span aria-live="polite" className="inline-flex max-w-full" data-process-state="">
      <StateLabel state={state} variant="pill" data-state={value}>
        {label}
      </StateLabel>
    </span>
  );
}
