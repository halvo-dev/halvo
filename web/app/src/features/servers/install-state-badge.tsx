import { useLingui } from "@lingui/react/macro";
import { type MapState, StateLabel } from "@/components/ui/state-mark";
import type { InstallState } from "@/lib/api";

/** The install state of a server (SPEC-0002 § Behavior 5), separate from provisioning and runtime. */
export function useInstallStateLabel() {
  const { t } = useLingui();
  return (state: InstallState): string => {
    switch (state) {
      case "pending":
        return t`Install pending`;
      case "running":
        return t`Installing`;
      case "succeeded":
        return t`Installed`;
      case "failed":
        return t`Install failed`;
      case "skipped":
        return t`Install skipped`;
    }
  };
}

/** The pill's map symbol: installing is the dashed ring (DESIGN.md "Status"). */
const installMark: Record<InstallState, MapState> = {
  pending: "installing",
  running: "installing",
  succeeded: "running",
  failed: "error",
  skipped: "offline",
};

export function InstallStateBadge({ state }: { state: InstallState }) {
  const label = useInstallStateLabel();
  return (
    <StateLabel state={installMark[state]} variant="pill" data-install-state={state}>
      {label(state)}
    </StateLabel>
  );
}
